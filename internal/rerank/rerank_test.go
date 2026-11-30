package rerank

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

func newTestReranker(t *testing.T, handler http.Handler) (*OpenAIReranker, func()) {
	t.Helper()
	server := httptest.NewServer(handler)
	client := NewOpenAI(config.RerankConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-key",
		Model:   "bge-reranker-v2-m3",
	}, server.Client())
	return client, server.Close
}

func TestRerankTopNAndIndex(t *testing.T) {
	reranker, closeFn := newTestReranker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("authorization = %q", got)
		}
		var req rerankRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		if req.TopN != 2 {
			t.Errorf("top_n = %d, want 2", req.TopN)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"index": 2, "relevance_score": 0.2},
				{"index": 0, "relevance_score": 0.9},
				{"index": 1, "relevance_score": 0.5},
			},
		})
	}))
	defer closeFn()

	results, err := reranker.Rerank(context.Background(), "q", []string{"a", "b", "c"}, 2)
	if err != nil {
		t.Fatalf("rerank: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	if results[0].Index != 0 || results[1].Index != 1 {
		t.Fatalf("unexpected order: %+v", results)
	}
}

func TestRerankSkipsOutOfRangeIndex(t *testing.T) {
	reranker, closeFn := newTestReranker(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"index": 99, "relevance_score": 0.99},
				{"index": 0, "relevance_score": 0.1},
			},
		})
	}))
	defer closeFn()

	results, err := reranker.Rerank(context.Background(), "q", []string{"a"}, 0)
	if err != nil {
		t.Fatalf("rerank: %v", err)
	}
	if len(results) != 1 || results[0].Index != 0 {
		t.Fatalf("results = %+v, want only index 0", results)
	}
}

func TestRerankNotConfigured(t *testing.T) {
	reranker := NewOpenAI(config.RerankConfig{}, nil)
	if _, err := reranker.Rerank(context.Background(), "q", []string{"a"}, 0); err != ErrNotConfigured {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}
