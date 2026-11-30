package embedding

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

func TestEmbedDimensionMismatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Errorf("path = %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 0, "embedding": []float32{0.1, 0.2}},
			},
		})
	}))
	defer server.Close()

	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{
		BaseURL: server.URL + "/v1",
		Model:   "bge-m3",
		Dim:     1024,
	}, server.Client())

	_, err := embedder.EmbedDocuments(context.Background(), []string{"hello"})
	if err == nil || !strings.Contains(err.Error(), "dimension mismatch") {
		t.Fatalf("err = %v, want dimension mismatch", err)
	}
	if !strings.Contains(err.Error(), "1024") {
		t.Fatalf("error should mention configured dimension: %v", err)
	}
}

func TestEmbedQueryUsesConfiguredDimension(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		if len(req.Input) != 1 || req.Input[0] != "查询" {
			t.Errorf("input = %v", req.Input)
		}
		vec := make([]float32, 1024)
		vec[0] = 0.5
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": vec}},
		})
	}))
	defer server.Close()

	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{
		BaseURL: server.URL + "/v1",
		Model:   "bge-m3",
		Dim:     1024,
	}, server.Client())

	vec, err := embedder.EmbedQuery(context.Background(), "查询")
	if err != nil {
		t.Fatalf("embed query: %v", err)
	}
	if len(vec) != 1024 {
		t.Fatalf("dimension = %d, want 1024", len(vec))
	}
	if embedder.Dimension() != 1024 {
		t.Fatalf("Dimension() = %d", embedder.Dimension())
	}
}

func TestEmbedDocumentsBatches(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode: %v", err)
		}
		requests.Add(1)
		data := make([]map[string]any, 0, len(req.Input))
		for i := range req.Input {
			data = append(data, map[string]any{"index": i, "embedding": []float32{1, 2, 3}})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()

	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{
		BaseURL:   server.URL + "/v1",
		Model:     "bge-m3",
		Dim:       3,
		BatchSize: 2,
	}, server.Client())

	texts := []string{"a", "b", "c", "d", "e"}
	vectors, err := embedder.EmbedDocuments(context.Background(), texts)
	if err != nil {
		t.Fatalf("embed: %v", err)
	}
	if len(vectors) != len(texts) {
		t.Fatalf("vectors = %d, want %d", len(vectors), len(texts))
	}
	if got := requests.Load(); got != 3 {
		t.Fatalf("requests = %d, want 3 batches", got)
	}
}

func TestEmbedRetriesOn5xx(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"temporary"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": []float32{1, 2, 3}}},
		})
	}))
	defer server.Close()

	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{
		BaseURL:    server.URL + "/v1",
		Model:      "bge-m3",
		Dim:        3,
		MaxRetries: 1,
	}, server.Client())
	embedder.backoffBase = time.Millisecond

	if _, err := embedder.EmbedDocuments(context.Background(), []string{"a"}); err != nil {
		t.Fatalf("embed: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2 (one retry)", got)
	}
}

func TestEmbedDoesNotRetryOn4xx(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad input"}}`))
	}))
	defer server.Close()

	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{
		BaseURL:    server.URL + "/v1",
		Model:      "bge-m3",
		Dim:        3,
		MaxRetries: 3,
	}, server.Client())
	embedder.backoffBase = time.Millisecond

	if _, err := embedder.EmbedDocuments(context.Background(), []string{"a"}); err == nil {
		t.Fatal("expected error")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1 (no retry on 4xx)", got)
	}
}

func TestEmbedRetriesOn429(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": []float32{1, 2, 3}}},
		})
	}))
	defer server.Close()

	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{
		BaseURL:    server.URL + "/v1",
		Model:      "bge-m3",
		Dim:        3,
		MaxRetries: 2,
	}, server.Client())
	embedder.backoffBase = time.Millisecond

	if _, err := embedder.EmbedDocuments(context.Background(), []string{"a"}); err != nil {
		t.Fatalf("embed: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
}

func TestEmbedNotConfigured(t *testing.T) {
	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{}, nil)
	_, err := embedder.EmbedDocuments(context.Background(), []string{"hello"})
	if err != ErrNotConfigured {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}
