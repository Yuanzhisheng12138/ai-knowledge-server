// Package rerank 定义重排序接口与 OpenAI 兼容适配器。
package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

// ErrNotConfigured 表示未配置 Rerank 服务。
var ErrNotConfigured = errors.New("rerank: service is not configured (set RERANK_BASE_URL)")

// Result 是重排序后的文档索引与分数。
type Result struct {
	Index int
	Score float64
}

// Reranker 对候选文本重新打分。
type Reranker interface {
	Rerank(ctx context.Context, query string, documents []string) ([]Result, error)
	Configured() bool
	Model() string
}

// OpenAIReranker 调用 OpenAI 兼容的 /rerank 接口（如 Jina、Cohere 风格）。
type OpenAIReranker struct {
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

// NewOpenAI 创建重排序客户端。
func NewOpenAI(cfg config.RerankConfig, client *http.Client) *OpenAIReranker {
	if client == nil {
		client = http.DefaultClient
	}
	return &OpenAIReranker{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		client:  client,
	}
}

func (r *OpenAIReranker) Configured() bool { return r != nil && r.baseURL != "" }
func (r *OpenAIReranker) Model() string    { return r.model }

type rerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n,omitempty"`
}

type rerankResponse struct {
	Results []struct {
		Index          int     `json:"index"`
		RelevanceScore float64 `json:"relevance_score"`
	} `json:"results"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Rerank 返回按相关性降序排列的结果。
func (r *OpenAIReranker) Rerank(ctx context.Context, query string, documents []string) ([]Result, error) {
	if !r.Configured() {
		return nil, ErrNotConfigured
	}
	if len(documents) == 0 {
		return nil, nil
	}

	body, err := json.Marshal(rerankRequest{
		Model:     r.model,
		Query:     query,
		Documents: documents,
		TopN:      len(documents),
	})
	if err != nil {
		return nil, fmt.Errorf("rerank: encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+"/rerank", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("rerank: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if r.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.apiKey)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank: request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("rerank: upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var parsed rerankResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("rerank: decode response: %w", err)
	}
	if parsed.Error != nil {
		return nil, fmt.Errorf("rerank: upstream error: %s", parsed.Error.Message)
	}

	results := make([]Result, 0, len(parsed.Results))
	for _, item := range parsed.Results {
		if item.Index < 0 || item.Index >= len(documents) {
			continue
		}
		results = append(results, Result{Index: item.Index, Score: item.RelevanceScore})
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Score > results[j].Score })
	return results, nil
}
