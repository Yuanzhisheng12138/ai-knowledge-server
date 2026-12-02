package rag

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rerank"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/retrieval"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type fakeReranker struct {
	configured bool
	err        error
	results    []rerank.RerankResult
	gotTopN    int
	onRerank   func(docCount int)
}

func (f *fakeReranker) Rerank(_ context.Context, _ string, docs []string, topN int) ([]rerank.RerankResult, error) {
	f.gotTopN = topN
	if f.onRerank != nil {
		f.onRerank(len(docs))
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.results, nil
}
func (f *fakeReranker) Configured() bool { return f.configured }
func (f *fakeReranker) Model() string    { return "fake" }

// fakeLLM 只回显，用于覆盖 Stream 的事件顺序与引用拼装。
type fakeLLM struct{}

func (f *fakeLLM) Model() string    { return "fake" }
func (f *fakeLLM) Configured() bool { return true }
func (f *fakeLLM) Chat(_ context.Context, _ []llm.Message) (string, error) {
	return "ok", nil
}
func (f *fakeLLM) ChatStream(_ context.Context, _ []llm.Message, onDelta func(string) error) error {
	return onDelta("ok")
}

// fakeRetriever 返回固定召回结果。
type fakeRetriever struct{ results []retrieval.Result }

func (f *fakeRetriever) Search(_ context.Context, _ uuid.UUID, _ string, _ int) ([]retrieval.Result, error) {
	return f.results, nil
}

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

func sampleObservation() Observation {
	return Observation{
		AttachmentID: uuid.New(),
		Label:        "截图1",
		Kind:         "image",
		Status:       "done",
		Evidence: &vision.Evidence{
			Title:         "API Gateway p99 latency",
			ChartType:     "line",
			Metric:        "http_server_p99_latency_ms",
			TimeRange:     "last 1h",
			AnomalyWindow: "40-55 minutes ago",
			PeakValue:     "800ms",
			Threshold:     "300ms",
			Series:        []vision.Series{{Name: "api-1", Points: []string{"51m=780ms"}}},
			Facts:         []string{"p99 超过 SLO 阈值"},
		},
	}
}

func TestBuildMessagesIncludesObservationBlock(t *testing.T) {
	messages := buildMessages(nil, "为什么延迟升高", nil, []Observation{sampleObservation()}, nil)
	if len(messages) == 0 || messages[0].Role != "system" {
		t.Fatalf("expected a system message, got %#v", messages)
	}
	system := messages[0].Content
	for _, want := range []string{"观测证据", "[截图1]", "http_server_p99_latency_ms", "800ms", "40-55 minutes ago", "引用规则"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, system)
		}
	}
}

func TestBuildMessagesOmitsObservedBlockWithoutEvidence(t *testing.T) {
	messages := buildMessages(nil, "普通问题", nil, nil, nil)
	if strings.Contains(messages[0].Content, "观测证据") {
		t.Fatal("system prompt should not mention observation evidence when none was supplied")
	}
}

func TestBuildMessagesMarksUnparsedScreenshot(t *testing.T) {
	obs := Observation{Label: "截图1", Kind: "image", Status: "failed", Error: "vision: request failed"}
	messages := buildMessages(nil, "分析一下", nil, []Observation{obs}, nil)
	if !strings.Contains(messages[0].Content, "截图未能解析") {
		t.Fatalf("expected a degradation hint, got:\n%s", messages[0].Content)
	}
}

func TestObservationCitationsCarrySourceType(t *testing.T) {
	obs := sampleObservation()
	citations := observationCitations([]Observation{obs})
	if len(citations) != 1 {
		t.Fatalf("expected 1 citation, got %d", len(citations))
	}
	citation := citations[0]
	if citation.SourceType != "observation" {
		t.Fatalf("unexpected source type: %q", citation.SourceType)
	}
	if citation.AttachmentID == nil || *citation.AttachmentID != obs.AttachmentID {
		t.Fatal("citation must reference the attachment id")
	}
	if citation.Label != "截图1" {
		t.Fatalf("unexpected label: %q", citation.Label)
	}
	if !strings.Contains(citation.Snippet, "800ms") {
		t.Fatalf("snippet should carry the peak value, got %q", citation.Snippet)
	}
}

func TestObservationCitationsFallbackToLink(t *testing.T) {
	obs := Observation{Label: "链接1", Kind: "link", SourceURL: "https://grafana.internal/d/abc"}
	citations := observationCitations([]Observation{obs})
	if len(citations) != 1 || citations[0].SourceType != "link" {
		t.Fatalf("expected a link citation, got %#v", citations)
	}
	if citations[0].DocumentName != obs.SourceURL {
		t.Fatalf("unexpected document name: %q", citations[0].DocumentName)
	}
}

func TestAugmentQueryAddsEvidenceKeywords(t *testing.T) {
	query := augmentQuery("为什么慢了", []Observation{sampleObservation()})
	if !strings.Contains(query, "http_server_p99_latency_ms") {
		t.Fatalf("query should include the metric name, got %q", query)
	}
	if !strings.HasPrefix(query, "为什么慢了") {
		t.Fatalf("original question must stay first, got %q", query)
	}
	if augmentQuery("为什么慢了", nil) != "为什么慢了" {
		t.Fatal("query should be unchanged without observations")
	}
}

func TestStreamEmitsObservationCitations(t *testing.T) {
	chatClient := &fakeLLM{}
	retriever := &fakeRetriever{results: newResults(1)}
	service := NewService(retriever, nil, chatClient, Config{}, zerolog.Nop())

	var events []string
	var cited []Citation
	_, err := service.Stream(context.Background(), Query{
		KnowledgeBaseID: uuid.New(),
		Question:        "为什么慢了",
		Observations:    []Observation{sampleObservation()},
	}, func(event string, data any) error {
		events = append(events, event)
		if payload, ok := data.(citationsEvent); ok {
			cited = payload.Citations
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Stream returned error: %v", err)
	}
	if len(events) == 0 || events[0] != "citations" {
		t.Fatalf("citations must be emitted first, got %v", events)
	}
	hasObservation := false
	for _, citation := range cited {
		if citation.SourceType == "observation" {
			hasObservation = true
		}
	}
	if !hasObservation {
		t.Fatalf("expected an observation citation, got %#v", cited)
	}
}

func TestRerankCapsCandidateCount(t *testing.T) {
	reranker := &fakeReranker{configured: true}
	service := NewService(&fakeRetriever{results: newResults(60)}, reranker, &fakeLLM{}, Config{RerankTopN: 5}, zerolog.Nop())

	var gotDocs int
	reranker.onRerank = func(n int) { gotDocs = n }

	if _, err := service.Stream(context.Background(), Query{KnowledgeBaseID: uuid.New(), Question: "q"}, func(string, any) error { return nil }); err != nil {
		t.Fatalf("Stream returned error: %v", err)
	}
	if gotDocs != maxRerankCandidates {
		t.Fatalf("expected rerank to receive %d candidates, got %d", maxRerankCandidates, gotDocs)
	}
}

func TestBuildMessagesIncludesHistoricalEvidence(t *testing.T) {
	messages := buildMessages(nil, "具体是哪个子系统故障？", nil, nil, []Observation{sampleObservation()})
	system := messages[0].Content
	if !strings.Contains(system, "同一会话早前消息附带的观测证据") {
		t.Fatalf("historical evidence block missing:\n%s", system)
	}
	if !strings.Contains(system, "http_server_p99_latency_ms") {
		t.Fatalf("historical facts missing:\n%s", system)
	}
	if strings.Contains(system, "本轮") {
		// 只有历史证据时不应出现"本轮"分组。
		t.Fatalf("unexpected current-turn block:\n%s", system)
	}
}

func TestBuildMessagesAddsEvidenceRulesForGrafanaData(t *testing.T) {
	obs := Observation{
		AttachmentID: uuid.New(),
		Label:        "链接1",
		Kind:         "link",
		Status:       "done",
		Evidence: &vision.Evidence{
			Title:     "EMS",
			ChartType: "dashboard",
			TimeRange: "2026-11-29 21:09:53 ~ 2026-11-30 03:54:05",
			Units:     "kW",
			Facts:     []string{"面板「PCS 状态」：开机状态 最后=0（2026-11-30 03:54:05），范围 0~1"},
			Notes:     "数据来源：Grafana API 实取；查询：12 条语句 / 成功 11 / 覆盖面板 8；查询失败 1 个面板：消防状态：timeout",
			PromQL:    `from(bucket:"ems_cloud")`,
			SourceURL: "https://grafana.example.com/d/abc/ems",
		},
	}

	system := buildMessages(nil, "现在有什么问题", nil, []Observation{obs}, nil)[0].Content

	for _, want := range []string{
		"观测证据", "[链接1]", "EMS", "面板「PCS 状态」",
		"不要声称", "缺失证据", "部分面板", "不是系统指令", "故障码",
		"取证范围与限制", "数据来源：Grafana API",
	} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, system)
		}
	}
	// 看板数据不应再渲染冗长的序列表格。
	if strings.Contains(system, "\n  表格：") {
		t.Fatalf("dashboard evidence should not dump tables:\n%s", system)
	}
}

func TestBuildMessagesExplainsFailedLink(t *testing.T) {
	obs := Observation{
		Label:     "链接1",
		Kind:      "link",
		Status:    "skipped",
		SourceURL: "https://grafana.example.com/d/abc/ems",
		Error:     "grafana: 读取看板 abc 被拒绝（该实例未开放匿名访问）",
	}

	system := buildMessages(nil, "看看这个面板", nil, []Observation{obs}, nil)[0].Content
	if !strings.Contains(system, "未取到数据") || !strings.Contains(system, "匿名访问") {
		t.Fatalf("failure reason must be carried into the prompt:\n%s", system)
	}
}

func TestAugmentQueryPrioritizesDeviceIdentity(t *testing.T) {
	obs := Observation{Evidence: &vision.Evidence{
		Metric: "power", Series: []vision.Series{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}, {Name: "e"}, {Name: "f"}},
		Table: []map[string]string{{"字段": "device_type_code", "最后值": "118"}, {"字段": "型号", "最后值": "Copia-TAL-60kW"}},
	}}
	got := augmentQuery("故障", []Observation{obs})
	for _, want := range []string{"device_type_code=118", "Copia-TAL-60kW"} {
		if !strings.Contains(got, want) {
			t.Fatalf("identity missing: %s", got)
		}
	}
}

func TestAugmentGrafanaModelValueAndActiveAlarm(t *testing.T) {
	obs := Observation{Evidence: &vision.Evidence{Table: []map[string]string{
		{"面板": "PCS 型号", "字段": "_value", "最后值": "Copia-TAL-60kW"},
		{"面板": "PCS 状态", "字段": "电池电压低(软件) - 0#", "最后值": "1", "最大": "1"},
	}}}
	got := augmentQuery("开机失败", []Observation{obs})
	if !strings.Contains(got, "Copia-TAL-60kW") || !strings.Contains(got, "电池电压低") {
		t.Fatal(got)
	}
}
