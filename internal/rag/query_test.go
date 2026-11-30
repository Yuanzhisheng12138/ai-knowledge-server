package rag

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rerank"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/retrieval"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type fakeReranker struct {
	configured bool
	err        error
	results    []rerank.RerankResult
	gotTopN    int
}

func (f *fakeReranker) Rerank(_ context.Context, _ string, docs []string, topN int) ([]rerank.RerankResult, error) {
	f.gotTopN = topN
	if f.err != nil {
		return nil, f.err
	}
	return f.results, nil
}
func (f *fakeReranker) Configured() bool { return f.configured }
func (f *fakeReranker) Model() string    { return "fake" }

func newResults(n int) []retrieval.Result {
	out := make([]retrieval.Result, n)
	for i := range out {
		out[i] = retrieval.Result{ChunkID: uuid.New(), Content: "c" + string(rune('a'+i))}
	}
	return out
}

func TestRerankAppliesTopN(t *testing.T) {
	results := newResults(6)
	rr := &fakeReranker{
		configured: true,
		results: []rerank.RerankResult{
			{Index: 4, Score: 0.9},
			{Index: 1, Score: 0.8},
			{Index: 2, Score: 0.7},
			{Index: 3, Score: 0.6},
			{Index: 5, Score: 0.5},
		},
	}
	svc := NewService(nil, rr, llm.NewEcho(), Config{RerankTopN: 3}, zerolog.Nop())

	out, err := svc.rerank(context.Background(), "q", results)
	if err != nil {
		t.Fatalf("rerank: %v", err)
	}
	if rr.gotTopN != 3 {
		t.Fatalf("topN = %d, want 3", rr.gotTopN)
	}
	if len(out) != 3 {
		t.Fatalf("results = %d, want 3", len(out))
	}
	if out[0].ChunkID != results[4].ChunkID || out[1].ChunkID != results[1].ChunkID {
		t.Fatalf("unexpected order")
	}
}

func TestRerankDegradesWhenOptional(t *testing.T) {
	results := newResults(4)
	svc := NewService(nil, &fakeReranker{configured: true, err: errors.New("boom")}, llm.NewEcho(), Config{}, zerolog.Nop())

	out, err := svc.rerank(context.Background(), "q", results)
	if err != nil {
		t.Fatalf("expected degrade, got error: %v", err)
	}
	if len(out) != len(results) || out[0].ChunkID != results[0].ChunkID {
		t.Fatalf("expected original order, got %d results", len(out))
	}
}

func TestRerankFailsWhenRequired(t *testing.T) {
	results := newResults(4)
	svc := NewService(nil, &fakeReranker{configured: true, err: errors.New("boom")}, llm.NewEcho(), Config{RerankRequired: true}, zerolog.Nop())

	if _, err := svc.rerank(context.Background(), "q", results); err == nil || !strings.Contains(err.Error(), "RERANK_REQUIRED") {
		t.Fatalf("err = %v, want RERANK_REQUIRED error", err)
	}
}

func TestRerankRequiredButNotConfigured(t *testing.T) {
	svc := NewService(nil, &fakeReranker{configured: false}, llm.NewEcho(), Config{RerankRequired: true}, zerolog.Nop())
	if _, err := svc.rerank(context.Background(), "q", newResults(3)); err == nil {
		t.Fatal("expected error when rerank is required but unconfigured")
	}
}

func TestRerankSkipsSingleResult(t *testing.T) {
	rr := &fakeReranker{configured: true, err: errors.New("should not be called"), gotTopN: -1}
	svc := NewService(nil, rr, llm.NewEcho(), Config{}, zerolog.Nop())
	out, err := svc.rerank(context.Background(), "q", newResults(1))
	if err != nil || len(out) != 1 {
		t.Fatalf("out=%d err=%v", len(out), err)
	}
	if rr.gotTopN != -1 {
		t.Fatal("reranker should not be called for a single result")
	}
}
