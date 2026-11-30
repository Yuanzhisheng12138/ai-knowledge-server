// Package embedding 定义文本向量化接口与 OpenAI 兼容适配器。
//
// 适配器同时兼容 OpenAI /v1/embeddings 与 Xinference 的 OpenAI 兼容模式，
// 本地 BGE-M3 只需把 EMBEDDING_BASE_URL 指向 Xinference 的 /v1 即可。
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
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

// ErrNotConfigured 表示未配置 Embedding 服务。
var ErrNotConfigured = errors.New("embedding: service is not configured (set EMBEDDING_BASE_URL)")

// Embedder 是文本向量化接口。
//
// 文档块与查询分别走 EmbedDocuments / EmbedQuery，便于后续按模型要求
// 使用不同的前缀（当前 BGE-M3 不需要，二者实现相同）。
type Embedder interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, query string) ([]float32, error)
	Dimension() int
	Configured() bool
}

// OpenAIEmbedder 调用 OpenAI 兼容的 /embeddings 接口。
type OpenAIEmbedder struct {
	baseURL    string
	apiKey     string
	model      string
	dim        int
	batchSize  int
	maxRetries int
	client     *http.Client
	// backoffBase 是重试退避基数，测试中可缩短。
	backoffBase time.Duration
}

// NewOpenAIEmbedder 创建 OpenAI 兼容的 Embedding 客户端。
// baseURL 需要包含版本前缀，例如 https://api.openai.com/v1。
func NewOpenAIEmbedder(cfg config.EmbeddingConfig, client *http.Client) *OpenAIEmbedder {
	if client == nil {
		client = http.DefaultClient
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = 8
	}
	maxRetries := cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	return &OpenAIEmbedder{
		baseURL:     strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:      cfg.APIKey,
		model:       cfg.Model,
		dim:         cfg.Dim,
		batchSize:   batchSize,
		maxRetries:  maxRetries,
		client:      client,
		backoffBase: 100 * time.Millisecond,
	}
}

func (e *OpenAIEmbedder) Configured() bool { return e != nil && e.baseURL != "" }

// Dimension 返回配置的向量维度（用于写入元数据与启动校验）。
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

// upstreamError 携带上游 HTTP 状态码，用于判断是否可重试。
type upstreamError struct {
	status int
	body   string
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("embedding: upstream status %d: %s", e.status, e.body)
}

// retryable 判断错误是否值得重试：仅网络错误、5xx 与 429 重试，4xx 不重试。
func retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ue *upstreamError
	if errors.As(err, &ue) {
		return ue.status == http.StatusTooManyRequests || ue.status >= 500
	}
	// 非 HTTP 状态错误视为网络/传输错误，可重试。
	return true
}

// EmbedDocuments 按 batchSize 分批向量化，失败时按配置重试。
func (e *OpenAIEmbedder) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	if !e.Configured() {
		return nil, ErrNotConfigured
	}
	if e.model == "" {
		return nil, fmt.Errorf("embedding: EMBEDDING_MODEL is empty")
	}
	if len(texts) == 0 {
		return nil, nil
	}

	vectors := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += e.batchSize {
		end := start + e.batchSize
		if end > len(texts) {
			end = len(texts)
		}
		batch, err := e.embedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, fmt.Errorf("embedding: batch %d-%d: %w", start, end-1, err)
		}
		vectors = append(vectors, batch...)
	}
	return vectors, nil
}

// EmbedQuery 向量化单条查询。
func (e *OpenAIEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	vectors, err := e.EmbedDocuments(ctx, []string{query})
	if err != nil {
		return nil, err
	}
	if len(vectors) != 1 {
		return nil, fmt.Errorf("embedding: expected 1 query vector, got %d", len(vectors))
	}
	return vectors[0], nil
}

// embedBatch 调用一次 /embeddings（含重试），并校验向量维度。
func (e *OpenAIEmbedder) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	var lastErr error
	for attempt := 0; attempt <= e.maxRetries; attempt++ {
		if attempt > 0 {
			if err := sleepWithContext(ctx, e.backoffBase*time.Duration(1<<(attempt-1))); err != nil {
				return nil, err
			}
		}

		vectors, err := e.doEmbed(ctx, texts)
		if err == nil {
			return vectors, nil
		}
		lastErr = err
		if !retryable(err) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("embedding: giving up after %d attempts: %w", e.maxRetries+1, lastErr)
}

func (e *OpenAIEmbedder) doEmbed(ctx context.Context, texts []string) ([][]float32, error) {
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
		return nil, &upstreamError{status: resp.StatusCode, body: strings.TrimSpace(string(msg))}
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
		// 维度必须与 EMBEDDING_DIM 完全一致，绝不静默截断或补零。
		if e.dim > 0 && len(v) != e.dim {
			return nil, fmt.Errorf("embedding: dimension mismatch: model returned %d, EMBEDDING_DIM is %d; check EMBEDDING_MODEL/EMBEDDING_DIM and re-embed documents", len(v), e.dim)
		}
	}
	return vectors, nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
