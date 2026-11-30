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

// ResponsesClient 调用 OpenAI「Responses API」（POST {baseURL}/responses）。
//
// 与 OpenAIClient 实现相同的 Client 接口，可通过 LLM_API_STYLE 在两种协议间切换。
type ResponsesClient struct {
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

// NewResponses 创建 Responses API 客户端。
// baseURL 需要包含版本前缀，例如 https://api.openai.com/v1。
func NewResponses(cfg config.LLMConfig, client *http.Client) *ResponsesClient {
	if client == nil {
		client = http.DefaultClient
	}
	return &ResponsesClient{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		client:  client,
	}
}

func (c *ResponsesClient) Model() string    { return c.model }
func (c *ResponsesClient) Configured() bool { return c != nil && c.baseURL != "" }

type responsesInputMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type responsesRequest struct {
	Model        string                  `json:"model"`
	Instructions string                  `json:"instructions,omitempty"`
	Input        []responsesInputMessage `json:"input"`
	Stream       bool                    `json:"stream,omitempty"`
}

type responsesError struct {
	Message string `json:"message"`
	Code    string `json:"code"`
	Type    string `json:"type"`
}

func (e *responsesError) text() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

type responsesContentPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responsesOutputItem struct {
	Type    string                 `json:"type"`
	Content []responsesContentPart `json:"content"`
}

type responsesResponse struct {
	ID     string                `json:"id"`
	Status string                `json:"status"`
	Output []responsesOutputItem `json:"output"`
	Error  *responsesError       `json:"error"`
	Usage  json.RawMessage       `json:"usage"`
}

type responsesStreamEvent struct {
	Type     string             `json:"type"`
	Delta    string             `json:"delta"`
	Text     string             `json:"text"`
	Message  string             `json:"message"`
	Error    *responsesError    `json:"error"`
	Response *responsesResponse `json:"response"`
}

// Chat 执行一次非流式 Responses API 调用。
func (c *ResponsesClient) Chat(ctx context.Context, messages []Message) (string, error) {
	if !c.Configured() {
		return "", ErrNotConfigured
	}

	resp, err := c.do(ctx, messages, false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var parsed responsesResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", fmt.Errorf("llm: decode responses api body: %w", err)
	}
	if parsed.Error != nil {
		return "", fmt.Errorf("llm: responses api error: %s", parsed.Error.text())
	}
	if parsed.Status == "failed" {
		return "", fmt.Errorf("llm: responses api reported failed status")
	}

	text := extractOutputText(parsed.Output)
	if text == "" {
		return "", fmt.Errorf("llm: responses api returned no output_text")
	}
	return text, nil
}

// ChatStream 流式调用 Responses API，逐段回调 output_text 增量。
func (c *ResponsesClient) ChatStream(ctx context.Context, messages []Message, onDelta func(string) error) error {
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

	// SSE 的 event: 行给出事件名，data: 行给出 JSON 载荷。
	eventName := ""
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}

		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			eventName = ""
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}

		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		sseEvent := eventName
		eventName = ""
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			return nil
		}

		var event responsesStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return fmt.Errorf("llm: decode responses api stream event: %w", err)
		}
		eventType := event.Type
		if eventType == "" {
			eventType = sseEvent
		}

		switch eventType {
		case "response.output_text.delta":
			if event.Delta == "" {
				continue
			}
			if err := onDelta(event.Delta); err != nil {
				return err
			}
		case "response.completed", "response.incomplete":
			return nil
		case "response.failed":
			return fmt.Errorf("llm: responses api failed: %s", streamErrorMessage(event))
		case "error":
			return fmt.Errorf("llm: responses api error: %s", streamErrorMessage(event))
		default:
			// response.created / in_progress / output_item.added / content_part.added
			// 等中间事件忽略；未知字段与未知事件不应导致失败。
			continue
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("llm: read responses api stream: %w", err)
	}
	return nil
}

func (c *ResponsesClient) do(ctx context.Context, messages []Message, stream bool) (*http.Response, error) {
	if c.model == "" {
		return nil, fmt.Errorf("llm: LLM_MODEL is empty")
	}

	reqBody := buildResponsesRequest(c.model, messages, stream)
	body, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("llm: encode responses api request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/responses", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("llm: build responses api request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: responses api request failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("llm: responses api status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

// buildResponsesRequest 把通用消息转换为 Responses API 请求：
// system 消息合并为 instructions，其余消息作为 input 数组。
func buildResponsesRequest(model string, messages []Message, stream bool) responsesRequest {
	var instructions []string
	input := make([]responsesInputMessage, 0, len(messages))
	for _, m := range messages {
		switch m.Role {
		case "system", "developer":
			if text := strings.TrimSpace(m.Content); text != "" {
				instructions = append(instructions, text)
			}
		default:
			input = append(input, responsesInputMessage{Role: m.Role, Content: m.Content})
		}
	}
	return responsesRequest{
		Model:        model,
		Instructions: strings.Join(instructions, "\n\n"),
		Input:        input,
		Stream:       stream,
	}
}

func extractOutputText(items []responsesOutputItem) string {
	var b strings.Builder
	for _, item := range items {
		for _, part := range item.Content {
			if part.Type == "output_text" {
				b.WriteString(part.Text)
			}
		}
	}
	return b.String()
}

// streamErrorMessage 从失败事件中提取可读错误信息，兼容多种网关字段布局。
func streamErrorMessage(event responsesStreamEvent) string {
	if event.Message != "" {
		return event.Message
	}
	if msg := event.Error.text(); msg != "" {
		return msg
	}
	if event.Response != nil {
		if msg := event.Response.Error.text(); msg != "" {
			return msg
		}
	}
	return "unknown error"
}
