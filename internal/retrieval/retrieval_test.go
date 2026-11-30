package retrieval

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"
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
