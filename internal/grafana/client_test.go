package grafana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

func newClient(t *testing.T, hosts ...string) *Client {
	t.Helper()
	return New(config.GrafanaConfig{AllowedHosts: hosts, TimeoutSeconds: 5, MaxPanels: 12})
}

func TestParsePanelLinkExtractsVarsAndRange(t *testing.T) {
	client := newClient(t, "grafana.example.com")
	link, err := client.ParsePanelLink(
		"https://grafana.example.com/d/C-nd6CrNk/ems?orgId=1&var-bucket=ems_cloud&var-hash=2930&viewPanel=12&from=1795986593703&to=1796010845481")
	if err != nil {
		t.Fatalf("ParsePanelLink returned error: %v", err)
	}
	if link.DashboardUID != "C-nd6CrNk" {
		t.Fatalf("unexpected dashboard uid: %q", link.DashboardUID)
	}
	if link.PanelID != 12 {
		t.Fatalf("unexpected panel id: %d", link.PanelID)
	}
	if link.Vars["bucket"] != "ems_cloud" || link.Vars["hash"] != "2930" {
		t.Fatalf("unexpected vars: %#v", link.Vars)
	}
	if link.From != 1795986593703 || link.To != 1796010845481 {
		t.Fatalf("unexpected range: %d-%d", link.From, link.To)
	}
	if link.BaseURL != "https://grafana.example.com" {
		t.Fatalf("unexpected base url: %q", link.BaseURL)
	}
}

func TestParsePanelLinkSupportsDSTyleAndRejectsNonPanel(t *testing.T) {
	client := newClient(t, "example.com")
	if _, err := client.ParsePanelLink("https://example.com/d-solo/abc/api?panelId=3"); err != nil {
		t.Fatalf("d-solo address should parse: %v", err)
	}
	if _, err := client.ParsePanelLink("https://example.com/api/health"); err == nil {
		t.Fatal("non-panel address should be rejected")
	}
}

func TestParsePanelLinkRejectsHostOutsideAllowlist(t *testing.T) {
	client := newClient(t, "grafana.example.com")
	_, err := client.ParsePanelLink("https://evil.internal/d/abc/x")
	if err == nil || !strings.Contains(err.Error(), "GRAFANA_ALLOWED_HOSTS") {
		t.Fatalf("expected allowlist rejection, got %v", err)
	}
}

func TestSubstituteInlinesVarsAndTimeRange(t *testing.T) {
	link := &PanelLink{Vars: map[string]string{"bucket": "ems_cloud", "deviceId": "dev-1"}, From: 0, To: 0}
	link.From, link.To = 1795986593703, 1796010845481

	query := `from(bucket:"${bucket}") |> filter(r._field=="x" and r.deviceId=="${deviceId}") |> range(start: v.timeRangeStart)`
	got := substitute(query, link)

	if strings.Contains(got, "${") {
		t.Fatalf("template vars were not substituted: %s", got)
	}
	if !strings.Contains(got, `bucket:"ems_cloud"`) || !strings.Contains(got, "dev-1") {
		t.Fatalf("unexpected substitution result: %s", got)
	}
	if !strings.Contains(got, "2026-11-29T21:09:53") {
		t.Fatalf("time range placeholder was not substituted: %s", got)
	}
}

// fakeGrafana 提供 dashboard 与 ds/query 两个接口。
func fakeGrafana(t *testing.T, wantQueryFragment string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/dashboards/uid/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dashboard": map[string]any{
					"title": "EMS",
					"panels": []map[string]any{
						{"id": 0, "type": "row", "title": "EMS"},
						{"id": 293, "type": "stat", "title": "额定功率", "targets": []map[string]any{
							{"refId": "A", "format": "time_series",
								"datasource": map[string]any{"type": "influxdb", "uid": "ds-1"},
								"query":      `from(bucket:"${bucket}") |> range(start: v.timeRangeStart)`},
						}},
					},
				},
			})
		case r.URL.Path == "/api/ds/query":
			var body dsQueryBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode ds/query: %v", err)
			}
			if len(body.Queries) != 1 {
				t.Fatalf("expected 1 query, got %d", len(body.Queries))
			}
			if !strings.Contains(body.Queries[0].Query, wantQueryFragment) {
				t.Fatalf("query was not substituted: %s", body.Queries[0].Query)
			}
			refID := body.Queries[0].RefID
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": map[string]any{
					refID: map[string]any{
						"status": 200,
						"frames": []map[string]any{{
							"schema": map[string]any{"fields": []map[string]any{
								{"name": "Time", "type": "time"},
								{"name": "ems_design_power", "type": "number"},
							}},
							"data": map[string]any{"values": [][]any{
								{1796010000000, 1796010843521},
								{110, 125},
							}},
						}},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestEvidenceReadsPanelData(t *testing.T) {
	server := fakeGrafana(t, "ems_cloud")
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	evidence, err := client.Evidence(context.Background(),
		"http://"+host+"/d/C-nd6CrNk/ems?var-bucket=ems_cloud&from=1795986593703&to=1796010845481",
		"有没有异常")
	if err != nil {
		t.Fatalf("Evidence returned error: %v", err)
	}
	if evidence.Title != "EMS" {
		t.Fatalf("unexpected title: %q", evidence.Title)
	}
	if len(evidence.Facts) != 1 || !strings.Contains(evidence.Facts[0], "额定功率") ||
		!strings.Contains(evidence.Facts[0], "125") {
		t.Fatalf("unexpected facts: %#v", evidence.Facts)
	}
	if len(evidence.Table) != 1 || evidence.Table[0]["字段"] != "ems_design_power" {
		t.Fatalf("unexpected table: %#v", evidence.Table)
	}
	if !strings.Contains(evidence.PromQL, "ems_cloud") {
		t.Fatalf("promql field should carry the query, got %q", evidence.PromQL)
	}
}

func TestEvidenceReturnsErrorWhenNoData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/dashboards/uid/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"dashboard": map[string]any{"title": "empty", "panels": []any{}}})
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	if _, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", ""); err == nil {
		t.Fatal("expected an error for a dashboard without queryable panels")
	}
}

func TestBuildQueriesPrioritizesPanelsMatchingQuestion(t *testing.T) {
	dash := &dashboardResponse{}
	dash.Dashboard.Title = "EMS"
	dash.Dashboard.Panels = []panel{
		{ID: 1, Type: "stat", Title: "额定功率", Targets: []target{{RefID: "A", Query: "q1", Datasource: json.RawMessage(`{"uid":"d"}`)}}},
		{ID: 2, Type: "row", Title: "PCS"},
	}

	client := newClient(t, "example.com")
	client.maxPanels = 1
	link := &PanelLink{DashboardUID: "abc", Vars: map[string]string{}}

	queries, _, _ := client.buildQueries(dash, link, "PCS 的功率是多少")
	if len(queries) != 1 {
		t.Fatalf("expected 1 query with maxPanels=1, got %d", len(queries))
	}
	if !strings.Contains(queries[0].Query, "q1") {
		t.Fatalf("unexpected query: %s", queries[0].Query)
	}
}

func TestRelevanceMatchesPanelPath(t *testing.T) {
	if got := relevance("PCS 功率", "帮我看看 PCS 数据"); got != 0 {
		t.Fatalf("expected a match, got rank %d", got)
	}
	if got := relevance("BMS 各簇电流", "水冷温度正常吗"); got != 1 {
		t.Fatalf("expected no match, got rank %d", got)
	}
}

func TestPickPanelsCoversEverySection(t *testing.T) {
	candidates := []panelCandidate{
		{path: "额定功率", section: "", order: 0},
		{path: "EMS100 状态", section: "", order: 1},
		{path: "PCS 功率", section: "pcs", order: 2},
		{path: "PCS 温度", section: "pcs", order: 3},
		{path: "BMS状态", section: "bms", order: 4},
		{path: "水冷状态", section: "水冷", order: 5},
	}
	picked := pickPanels(candidates, 4)

	sections := map[string]bool{}
	for _, p := range picked {
		if p.section != "" {
			sections[p.section] = true
		}
	}
	for _, want := range []string{"pcs", "bms", "水冷"} {
		if !sections[want] {
			t.Fatalf("section %q should be covered, got %#v", want, picked)
		}
	}
	if len(picked) != 4 {
		t.Fatalf("expected 4 panels, got %d", len(picked))
	}
	// 输出应保持原始顺序。
	prev := -1
	for _, p := range picked {
		if p.order < prev {
			t.Fatalf("picked panels are not in original order: %#v", picked)
		}
		prev = p.order
	}
}
