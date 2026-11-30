// Package llm 定义对话模型接口，并提供 OpenAI 兼容适配器与本地回显降级实现。
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

// ErrNotConfigured 表示未配置 LLM 服务。
var ErrNotConfigured = errors.New("llm: service is not configured (set LLM_BASE_URL)")

// Message 是对话消息。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Client 是对话模型客户端。
type Client interface {
	Model() string
	Chat(ctx context.Context, messages []Message) (string, error)
	ChatStream(ctx context.Context, messages []Message, onDelta func(string) error) error
	Configured() bool
}

// OpenAIClient 调用 OpenAI 兼容的 /chat/completions 接口。
type OpenAIClient struct {
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

// NewOpenAI 创建 OpenAI 兼容客户端。
// baseURL 需要包含版本前缀，例如 https://api.openai.com/v1。
func NewOpenAI(cfg config.LLMConfig, client *http.Client) *OpenAIClient {
	if client == nil {
		client = http.DefaultClient
	}
	return &OpenAIClient{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		client:  client,
	}
}

func (c *OpenAIClient) Model() string    { return c.model }
func (c *OpenAIClient) Configured() bool { return c != nil && c.baseURL != "" }

type chatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Stream   bool      `json:"stream"`
}

type chatResponse struct {
	Choices []struct {
		Message      Message `json:"message"`
		Delta        Message `json:"delta"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat 执行一次非流式对话。
func (c *OpenAIClient) Chat(ctx context.Context, messages []Message) (string, error) {
	if !c.Configured() {
		return "", ErrNotConfigured
	}
	resp, err := c.do(ctx, messages, false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var parsed chatResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", fmt.Errorf("llm: decode response: %w", err)
	}
	if parsed.Error != nil {
		return "", fmt.Errorf("llm: upstream error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("llm: empty choices in response")
	}
	return parsed.Choices[0].Message.Content, nil
}

// ChatStream 流式对话，逐段回调模型输出。
func (c *OpenAIClient) ChatStream(ctx context.Context, messages []Message, onDelta func(string) error) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	resp, err := c.do(ctx, messages, true)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}

		var chunk chatResponse
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return fmt.Errorf("llm: decode stream chunk: %w", err)
		}
		if chunk.Error != nil {
			return fmt.Errorf("llm: upstream error: %s", chunk.Error.Message)
		}
		for _, choice := range chunk.Choices {
			if choice.Delta.Content == "" {
				continue
			}
			if err := onDelta(choice.Delta.Content); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("llm: read stream: %w", err)
	}
	return nil
}

func (c *OpenAIClient) do(ctx context.Context, messages []Message, stream bool) (*http.Response, error) {
	if c.model == "" {
		return nil, fmt.Errorf("llm: LLM_MODEL is empty")
	}
	body, err := json.Marshal(chatRequest{Model: c.model, Messages: messages, Stream: stream})
	if err != nil {
		return nil, fmt.Errorf("llm: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("llm: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: request failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("llm: upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

// EchoClient 在未配置 LLM 时提供本地回显，保证 SSE 链路可演示。
// 它不会产生真实回答，生产环境必须配置 LLM。
type EchoClient struct{}

// NewEcho 创建本地回显客户端。
func NewEcho() *EchoClient { return &EchoClient{} }

func (e *EchoClient) Model() string    { return "echo" }
func (e *EchoClient) Configured() bool { return false }

func (e *EchoClient) Chat(_ context.Context, messages []Message) (string, error) {
	return e.reply(messages), nil
}

func (e *EchoClient) ChatStream(ctx context.Context, messages []Message, onDelta func(string) error) error {
	for _, r := range e.reply(messages) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := onDelta(string(r)); err != nil {
			return err
		}
	}
	return nil
}

func (e *EchoClient) reply(messages []Message) string {
	question := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" {
			question = messages[i].Content
			break
		}
	}
	return "（当前未配置 LLM，以下为本地回显，仅用于验证流式链路）\n\n" + question
}
