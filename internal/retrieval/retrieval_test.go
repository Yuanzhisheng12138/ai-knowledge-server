package retrieval

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/embedding"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestQueryTerms(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  []string
	}{
		{name: "single chinese phrase", query: "逆变器过温", want: []string{"逆变器过温"}},
		{name: "english code", query: "E002", want: []string{"e002"}},
		{name: "mixed english and chinese", query: "E002 逆变器过温", want: []string{"e002", "逆变器过温"}},
		{name: "mixed with sentence suffix", query: "E001 电池组过压怎么处理", want: []string{"e001", "电池组过压怎么处理"}},
		{name: "punctuation splits terms", query: "E002，逆变器过温。", want: []string{"e002", "逆变器过温"}},
		{name: "duplicates removed", query: "E002 e002 E002", want: []string{"e002"}},
		{name: "underscore kept", query: "fault_code E002", want: []string{"fault_code", "e002"}},
		{name: "empty", query: "   ，。！ ", want: []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := QueryTerms(tc.query)
			if len(got) == 0 && len(tc.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("QueryTerms(%q) = %#v, want %#v", tc.query, got, tc.want)
			}
		})
	}
}

func TestQueryTermsCapsTermCount(t *testing.T) {
	query := ""
	for i := 0; i < maxQueryTerms+5; i++ {
		query += "term" + string(rune('a'+i%26)) + " "
	}
	if got := len(QueryTerms(query)); got > maxQueryTerms {
		t.Fatalf("terms = %d, want <= %d", got, maxQueryTerms)
	}
}

func TestBuildORTSQuery(t *testing.T) {
	tests := []struct {
		name  string
		terms []string
		want  string
	}{
		{name: "single", terms: []string{"逆变器过温"}, want: "'逆变器过温'"},
		{name: "mixed", terms: []string{"e002", "逆变器过温"}, want: "'e002' | '逆变器过温'"},
		{name: "empty", terms: []string{}, want: ""},
		{name: "skips empty term", terms: []string{"e002", ""}, want: "'e002'"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := BuildORTSQuery(tc.terms); got != tc.want {
				t.Fatalf("BuildORTSQuery(%#v) = %q, want %q", tc.terms, got, tc.want)
			}
		})
	}
}

func TestKeywordSearchEmptyQueryReturnsNoResults(t *testing.T) {
	svc := &Service{}
	// 纯标点查询没有 term，应在访问数据库前直接返回空结果。
	results, err := svc.KeywordSearch(context.Background(), uuid.Nil, "，。！", 5)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(results) != 0 {
		t.Fatalf("expected no results, got %d", len(results))
	}
}

func TestResultPageJSONIsNullWhenUnknown(t *testing.T) {
	payload, err := json.Marshal(Result{Content: "x"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if page, ok := decoded["page"]; !ok || page != nil {
		t.Fatalf("page = %v (present=%v), want null", page, ok)
	}

	three := 3
	payload, err = json.Marshal(Result{Content: "x", Page: &three})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if page, ok := decoded["page"].(float64); !ok || page != 3 {
		t.Fatalf("page = %v, want 3", decoded["page"])
	}
}

func makeResult(id uuid.UUID, content string) Result {
	return Result{ChunkID: id, DocumentID: uuid.New(), DocumentName: "doc.md", Content: content}
}

func TestFuseRRFOrderAndDedupe(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	vector := []Result{makeResult(a, "A"), makeResult(b, "B")}
	keyword := []Result{makeResult(b, "B"), makeResult(c, "C")}

	fused := FuseRRF(60, vector, keyword)
	if len(fused) != 3 {
		t.Fatalf("fused = %d, want 3 (dedupe by chunk id)", len(fused))
	}
	// B 命中两路，RRF 分数最高。
	if fused[0].ChunkID != b {
		t.Fatalf("top result = %s, want B (%s)", fused[0].ChunkID, b)
	}
	// A 与 C 各命中一路的 rank 1/rank 2：A 在向量路 rank1，C 在关键词路 rank2。
	if fused[1].ChunkID != a || fused[2].ChunkID != c {
		t.Fatalf("unexpected order: %s, %s", fused[1].ChunkID, fused[2].ChunkID)
	}

	wantB := 1.0/62 + 1.0/61
	if diff := fused[0].Score - wantB; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("B score = %v, want %v", fused[0].Score, wantB)
	}
	if cScores := fused[1].Score; cScores <= fused[2].Score {
		t.Fatalf("rank1 should outrank rank2: %v <= %v", fused[1].Score, fused[2].Score)
	}
}

func TestFuseRRFStableTieBreak(t *testing.T) {
	a := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	b := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	// 两路 rank 相同：分数相同时按 chunk id 稳定排序。
	fused := FuseRRF(60, []Result{makeResult(b, "B")}, []Result{makeResult(a, "A")})
	if len(fused) != 2 || fused[0].ChunkID != a || fused[1].ChunkID != b {
		t.Fatalf("expected stable tie-break by id, got %s then %s", fused[0].ChunkID, fused[1].ChunkID)
	}
}

func TestCombineDegradesOnSinglePathFailure(t *testing.T) {
	id := uuid.New()
	vectorRecall := func() ([]Result, error) { return nil, errors.New("vector down") }
	keywordRecall := func() ([]Result, error) { return []Result{makeResult(id, "hit")}, nil }

	results, err := combine(vectorRecall, keywordRecall, 60, 0, zerolog.Nop())
	if err != nil {
		t.Fatalf("expected degrade, got error: %v", err)
	}
	if len(results) != 1 || results[0].ChunkID != id {
		t.Fatalf("unexpected results: %+v", results)
	}
}

func TestCombineFailsWhenBothPathsFail(t *testing.T) {
	vectorRecall := func() ([]Result, error) { return nil, errors.New("vector down") }
	keywordRecall := func() ([]Result, error) { return nil, errors.New("keyword down") }

	if _, err := combine(vectorRecall, keywordRecall, 60, 0, zerolog.Nop()); err == nil {
		t.Fatal("expected error when both paths fail")
	}
}

func TestCombineHonorsLimit(t *testing.T) {
	var keyword []Result
	for i := 0; i < 10; i++ {
		keyword = append(keyword, makeResult(uuid.New(), "c"))
	}
	vectorRecall := func() ([]Result, error) { return nil, nil }
	keywordRecall := func() ([]Result, error) { return keyword, nil }

	results, err := combine(vectorRecall, keywordRecall, 60, 3, zerolog.Nop())
	if err != nil {
		t.Fatalf("combine: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("results = %d, want 3", len(results))
	}
}

func TestCombineAllowsUnconfiguredEmbedding(t *testing.T) {
	id := uuid.New()
	vectorRecall := func() ([]Result, error) { return nil, embedding.ErrNotConfigured }
	keywordRecall := func() ([]Result, error) { return []Result{makeResult(id, "hit")}, nil }

	results, err := combine(vectorRecall, keywordRecall, 60, 0, zerolog.Nop())
	if err != nil {
		t.Fatalf("unconfigured embedding should not fail search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
}

func TestEventIdentifiers(t *testing.T) {
	if got := EventIdentifiers("device_type_code=118 power=27"); len(got) != 1 || got[0] != "device_type_code=118" {
		t.Fatalf("identifiers: %v", got)
	}
	if got := EventIdentifiers("Copia-TAL-60kW 故障"); len(got) != 2 || got[0] != "device_type=Copia-TAL-60kW" {
		t.Fatalf("model: %v", got)
	}
	if got := EventIdentifiers("power 118 at 08:47"); len(got) != 0 {
		t.Fatalf("unexpected: %v", got)
	}
}
