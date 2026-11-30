// Package embedding 定义文本向量化接口与 OpenAI 兼容适配器。
package embedding

import (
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

// ErrNotConfigured 表示未配置 Embedding 服务。
var ErrNotConfigured = errors.New("embedding: service is not configured (set EMBEDDING_BASE_URL)")

// Embedder 把文本批量转换为向量。
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Dimension() int
	Configured() bool
}

// OpenAIEmbedder 调用 OpenAI 兼容的 /embeddings 接口。
type OpenAIEmbedder struct {
	baseURL string
	apiKey  string
	model   string
	dim     int
	client  *http.Client
}

// NewOpenAIEmbedder 创建 OpenAI 兼容的 Embedding 客户端。
// baseURL 需要包含版本前缀，例如 https://api.openai.com/v1。
func NewOpenAIEmbedder(cfg config.EmbeddingConfig, client *http.Client) *OpenAIEmbedder {
	if client == nil {
		client = http.DefaultClient
	}
	return &OpenAIEmbedder{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		dim:     cfg.Dim,
		client:  client,
	}
}

func (e *OpenAIEmbedder) Configured() bool { return e != nil && e.baseURL != "" }

func (e *OpenAIEmbedder) Dimension() int { return e.dim }

type embeddingRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	EncodingFormat string   `json:"encoding_format,omitempty"`
}

type embeddingResponse struct {
	Data []struct {
		Embedding []float32 `json:"embedding"`
		Index     int       `json:"index"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Embed 批量向量化文本。
func (e *OpenAIEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if !e.Configured() {
		return nil, ErrNotConfigured
	}
	if e.model == "" {
		return nil, fmt.Errorf("embedding: EMBEDDING_MODEL is empty")
	}
	if len(texts) == 0 {
		return nil, nil
	}

	body, err := json.Marshal(embeddingRequest{Model: e.model, Input: texts})
	if err != nil {
		return nil, fmt.Errorf("embedding: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embedding: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if e.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.apiKey)
	}

	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding: request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("embedding: upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var parsed embeddingResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("embedding: decode response: %w", err)
	}
	if parsed.Error != nil {
		return nil, fmt.Errorf("embedding: upstream error: %s", parsed.Error.Message)
	}

	vectors := make([][]float32, len(texts))
	for _, item := range parsed.Data {
		if item.Index < 0 || item.Index >= len(vectors) {
			return nil, fmt.Errorf("embedding: invalid index %d in response", item.Index)
		}
		vectors[item.Index] = item.Embedding
	}
	for i, v := range vectors {
		if len(v) == 0 {
			return nil, fmt.Errorf("embedding: empty vector at index %d", i)
		}
		if e.dim > 0 && len(v) != e.dim {
			return nil, fmt.Errorf("embedding: dimension mismatch: got %d, want %d (check EMBEDDING_DIM)", len(v), e.dim)
		}
	}
	return vectors, nil
}
