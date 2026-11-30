package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
		Model:   "test-model",
		Dim:     3,
	}, server.Client())

	_, err := embedder.Embed(context.Background(), []string{"hello"})
	if err == nil || !strings.Contains(err.Error(), "dimension mismatch") {
		t.Fatalf("err = %v, want dimension mismatch", err)
	}
}

func TestEmbedNotConfigured(t *testing.T) {
	embedder := NewOpenAIEmbedder(config.EmbeddingConfig{}, nil)
	_, err := embedder.Embed(context.Background(), []string{"hello"})
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}
