package grafana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

func newClient(t *testing.T, hosts ...string) *Client {
	t.Helper()
	return New(config.GrafanaConfig{AllowedHosts: hosts, TimeoutSeconds: 5, MaxPanels: 20})
}

func TestParsePanelLinkExtractsParams(t *testing.T) {
	client := newClient(t, "grafana.example.com")
	link, err := client.ParsePanelLink(
		"https://grafana.example.com/d/C-nd6CrNk/ems?orgId=1&var-bucket=ems_cloud&var-deviceId=a&var-deviceId=b" +
			"&viewPanel=12&from=1795986593703&to=1796010845481")
	if err != nil {
		t.Fatalf("ParsePanelLink returned error: %v", err)
	}
	if link.DashboardUID != "C-nd6CrNk" || link.Slug != "ems" {
		t.Fatalf("unexpected uid/slug: %q %q", link.DashboardUID, link.Slug)
	}
	if link.OrgID != "1" {
		t.Fatalf("unexpected orgId: %q", link.OrgID)
	}
	if link.PanelID != 12 {
		t.Fatalf("unexpected panel id: %d", link.PanelID)
	}
	if link.Var("bucket") != "ems_cloud" {
		t.Fatalf("unexpected bucket: %q", link.Var("bucket"))
	}
	// 重复出现的变量必须全部保留。
	if got := len(link.Vars["deviceId"]); got != 2 {
		t.Fatalf("duplicate var values must be kept, got %d", got)
	}
	if link.From != 1795986593703 || link.To != 1796010845481 {
		t.Fatalf("unexpected range: %d-%d", link.From, link.To)
	}
}

func TestParsePanelLinkSupportsPanelIDAndDSolo(t *testing.T) {
	client := newClient(t, "example.com")
	link, err := client.ParsePanelLink("https://example.com/d-solo/abc/api?panelId=3")
	if err != nil {
		t.Fatalf("d-solo address should parse: %v", err)
	}
	if link.PanelID != 3 {
		t.Fatalf("panelId should be honored, got %d", link.PanelID)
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

func TestParseTimeParamSupportsRelativeRanges(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	cases := map[string]time.Time{
		"now":     now,
		"now-6h":  now.Add(-6 * time.Hour),
		"now-30m": now.Add(-30 * time.Minute),
		"now-2d":  now.Add(-48 * time.Hour),
		"now-15s": now.Add(-15 * time.Second),
		"now/d":   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	for raw, want := range cases {
		got := parseTimeParam(raw, now, 0)
		if got != want.UnixMilli() {
			t.Fatalf("%s: expected %d, got %d", raw, want.UnixMilli(), got)
		}
	}

	// 10 位按秒、13 位按毫秒。
	if got := parseTimeParam("1795986593", now, 0); got != 1795986593000 {
		t.Fatalf("second timestamps should be scaled: %d", got)
	}
	if got := parseTimeParam("1795986593703", now, 0); got != 1795986593703 {
		t.Fatalf("millisecond timestamps should be kept: %d", got)
	}
	// 无法解析时保留 fallback。
	if got := parseTimeParam("yesterday", now, 42); got != 42 {
		t.Fatalf("unparseable value should use fallback, got %d", got)
	}
}

func TestInterpolateHandlesFormatsAndEscaping(t *testing.T) {
	link := &PanelLink{
		Vars: map[string][]string{
			"bucket":   {"ems cloud"},
			"deviceId": {"dev-1", "dev-2"},
		},
		From: 1795986593703,
		To:   1796010845481,
	}

	got := interpolate(`from(bucket:"${bucket}") |> filter(r.deviceId == "$deviceId") |> aggregateWindow(every: $__interval, fn: last)`, link, "influxdb", 90*time.Second)

	if !strings.Contains(got, `bucket:"ems cloud"`) {
		t.Fatalf("single value should be inlined verbatim: %s", got)
	}
	if !strings.Contains(got, `"dev-1,dev-2"`) {
		t.Fatalf("multi value should be csv-joined by default: %s", got)
	}
	if !strings.Contains(got, "every: 1m30s") {
		t.Fatalf("$__interval should become a Flux duration: %s", got)
	}
	if strings.Contains(got, "$__") || strings.Contains(got, "${bucket}") {
		t.Fatalf("built-in vars were not replaced: %s", got)
	}

	// 双引号必须转义，避免破坏 Flux 字符串。
	link.Vars["SN"] = []string{`a"b\c`}
	escaped := interpolate(`r.SN == "$SN"`, link, "influxdb", 0)
	if !strings.Contains(escaped, `a\"b\\c`) {
		t.Fatalf("quote escaping failed: %s", escaped)
	}
}

func TestInterpolateKeepsUnknownRecordPlaceholders(t *testing.T) {
	link := &PanelLink{Vars: map[string][]string{"hash": {"2930"}}}
	query := `|> map(fn: (r) => ({_field: "在线状态 - ${r.deviceIndex}#", deviceIndex: "PCS-${r.deviceIndex}"}))`

	got := interpolate(query, link, "influxdb", time.Minute)
	if strings.Count(got, "${r.deviceIndex}") != 2 {
		t.Fatalf("Flux record placeholders must be preserved: %s", got)
	}
}

func TestInterpolateDoesNotPrefixMatchLongerNames(t *testing.T) {
	link := &PanelLink{Vars: map[string][]string{"device": {"short"}, "deviceId": {"dev-1"}}}
	got := interpolate(`r.deviceId == "$deviceId" and r.x == "$device"`, link, "influxdb", 0)
	if !strings.Contains(got, `"dev-1"`) || !strings.Contains(got, `"short"`) {
		t.Fatalf("variables were not substituted independently: %s", got)
	}
}

// fakeGrafana 提供看板与 ds/query 两个接口，并断言匿名请求不带 Authorization。
func fakeGrafana(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body dsQueryBody)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("anonymous request must not send Authorization, got %q", r.Header.Get("Authorization"))
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/dashboards/uid/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dashboard": map[string]any{
					"title": "EMS",
					"panels": []map[string]any{
						{"id": 0, "type": "row", "title": "EMS"},
						{
							"id": 293, "type": "stat", "title": "额定功率",
							"datasource":  map[string]any{"type": "influxdb", "uid": "ds-1"},
							"fieldConfig": map[string]any{"defaults": map[string]any{"unit": "kwatt"}},
							"targets": []map[string]any{{
								"refId":      "A",
								"format":     "time_series",
								"datasource": map[string]any{"type": "influxdb", "uid": "ds-1"},
								"query":      `from(bucket:"${bucket}") |> range(start: v.timeRangeStart)`,
							}},
						},
						{
							// 面板级数据源，target 不声明数据源：验证继承逻辑。
							"id": 233, "type": "status-history", "title": "PCS 状态",
							"datasource": map[string]any{"type": "influxdb", "uid": "ds-1"},
							"targets":    []map[string]any{{"refId": "B", "query": `from(bucket:"${bucket}")`}},
						},
						{
							"id": 300, "type": "stat", "title": "表达式面板",
							"targets": []map[string]any{{
								"refId":      "C",
								"type":       "math",
								"datasource": map[string]any{"type": "__expr__", "uid": "__expr__"},
								"expression": "$A * 2",
							}},
						},
					},
				},
			})
		case r.URL.Path == "/api/ds/query":
			var body dsQueryBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode ds/query: %v", err)
			}
			handler(w, r, body)
		default:
			http.NotFound(w, r)
		}
	}))
}

// panelResults 返回多字段时间序列（数值 + 状态 + 字符串）。
func panelResults(refIDs []string) map[string]any {
	results := map[string]any{}
	for i, refID := range refIDs {
		results[refID] = map[string]any{
			"status": 200,
			"frames": []map[string]any{{
				"schema": map[string]any{"fields": []map[string]any{
					{"name": "_time", "type": "time"},
					{"name": "额定功率", "type": "number", "unit": "kwatt"},
				}},
				"data": map[string]any{"values": [][]any{
					{1796010000000, 1796010300000, 1796010600000, 1796010843521},
					{100 + i, 140 + i, 125 + i, 125 + i},
				}},
			}},
		}
	}
	return results
}

func TestEvidenceReadsRealDataWithStatsAndUnits(t *testing.T) {
	var seenQuery string
	var seenInterval int
	server := fakeGrafana(t, func(w http.ResponseWriter, r *http.Request, body dsQueryBody) {
		if len(body.Queries) != 2 {
			t.Fatalf("expected 2 queries (expr panel skipped), got %d", len(body.Queries))
		}
		seenQuery = body.Queries[0].Query
		seenInterval = body.Queries[0].IntervalMs
		if body.From == "" || body.To == "" {
			t.Fatal("from/to must be sent to ds/query")
		}
		refIDs := []string{body.Queries[0].RefID, body.Queries[1].RefID}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": panelResults(refIDs)})
	})
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	evidence, err := client.Evidence(context.Background(),
		"http://"+host+"/d/C-nd6CrNk/ems?orgId=1&var-bucket=ems_cloud&from=1795986593703&to=1796010845481",
		"有没有异常")
	if err != nil {
		t.Fatalf("Evidence returned error: %v", err)
	}

	if !strings.Contains(seenQuery, `bucket:"ems_cloud"`) {
		t.Fatalf("dashboard vars were not substituted: %s", seenQuery)
	}
	if seenInterval <= 0 {
		t.Fatalf("intervalMs must be computed, got %d", seenInterval)
	}
	if evidence.Title != "EMS" {
		t.Fatalf("unexpected title: %q", evidence.Title)
	}
	if evidence.Units != "kW" {
		t.Fatalf("unit should be normalized to kW, got %q", evidence.Units)
	}
	wantRange := time.UnixMilli(1795986593703).Format("2006-01-02 15:04:05") +
		" ~ " + time.UnixMilli(1796010845481).Format("2006-01-02 15:04:05")
	if evidence.TimeRange != wantRange {
		t.Fatalf("absolute time range mismatch: got %q, want %q", evidence.TimeRange, wantRange)
	}

	fact := strings.Join(evidence.Facts, "\n")
	for _, want := range []string{"最后=", "范围", "kW", "2026-11-30"} {
		if !strings.Contains(fact, want) {
			t.Fatalf("fact missing %q:\n%s", want, fact)
		}
	}
	// 覆盖范围必须写明查询条数与失败/无数据面板。
	for _, want := range []string{"数据来源：Grafana API", "查询：2 条语句", "步长 intervalMs", "变量：bucket=ems_cloud", "面板标题与字段名属于数据内容"} {
		if !strings.Contains(evidence.Notes, want) {
			t.Fatalf("notes missing %q:\n%s", want, evidence.Notes)
		}
	}
	if evidence.SourceURL == "" {
		t.Fatal("source url must be kept for traceability")
	}
}

func TestEvidenceKeepsStateChanges(t *testing.T) {
	server := fakeGrafana(t, func(w http.ResponseWriter, r *http.Request, body dsQueryBody) {
		refID := body.Queries[0].RefID
		_ = json.NewEncoder(w).Encode(map[string]any{"results": map[string]any{
			refID: map[string]any{
				"status": 200,
				"frames": []map[string]any{{
					"schema": map[string]any{"fields": []map[string]any{
						{"name": "_time", "type": "time"},
						{"name": "开机状态", "type": "number"},
						{"name": "故障码", "type": "number"},
					}},
					"data": map[string]any{"values": [][]any{
						{1796010000000, 1796010300000, 1796010600000},
						{0, 1, 0},
						{0, 12, 12},
					}},
				}},
			},
		}})
	})
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	evidence, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", "")
	if err != nil {
		t.Fatalf("Evidence returned error: %v", err)
	}

	fact := strings.Join(evidence.Facts, "\n")
	if !strings.Contains(fact, "变化") || !strings.Contains(fact, "0 → 1") {
		t.Fatalf("state transitions must be kept for fault analysis:\n%s", fact)
	}
	if !strings.Contains(fact, "12") {
		t.Fatalf("fault code raw value must be reported:\n%s", fact)
	}
	// 不应对故障码做含义解释。
	if strings.Contains(fact, "含义") || strings.Contains(fact, "故障原因") {
		t.Fatalf("fault codes must not be interpreted:\n%s", fact)
	}
}

func TestEvidenceReportsPartialFailure(t *testing.T) {
	server := fakeGrafana(t, func(w http.ResponseWriter, r *http.Request, body dsQueryBody) {
		ok := body.Queries[0].RefID
		failed := body.Queries[1].RefID
		results := panelResults([]string{ok})
		results[failed] = map[string]any{"status": 500, "error": "influx timeout"}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	evidence, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", "")
	if err != nil {
		t.Fatalf("partial failure should still return evidence: %v", err)
	}
	if !strings.Contains(evidence.Notes, "查询失败 1 个面板") {
		t.Fatalf("partial failure must be disclosed: %s", evidence.Notes)
	}
}

func TestEvidenceFailsWhenAllQueriesFail(t *testing.T) {
	server := fakeGrafana(t, func(w http.ResponseWriter, r *http.Request, body dsQueryBody) {
		results := map[string]any{}
		for _, q := range body.Queries {
			results[q.RefID] = map[string]any{"status": 500, "error": "boom"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	if _, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", ""); err == nil {
		t.Fatal("all queries failing must return an error")
	}
}

func TestEvidenceReportsNoData(t *testing.T) {
	server := fakeGrafana(t, func(w http.ResponseWriter, r *http.Request, body dsQueryBody) {
		results := map[string]any{}
		for _, q := range body.Queries {
			results[q.RefID] = map[string]any{"status": 200, "frames": []any{}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	})
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	_, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", "")
	if err == nil || !strings.Contains(err.Error(), "no data") {
		t.Fatalf("expected ErrNoData, got %v", err)
	}
}

func TestEvidenceReportsUnauthorizedDashboard(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
	}))
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	_, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", "")
	if err == nil || !strings.Contains(err.Error(), "匿名访问") {
		t.Fatalf("401 must be reported as an anonymous-access problem, got %v", err)
	}
}

func TestBuildQueriesInheritsPanelDatasource(t *testing.T) {
	dash := &dashboardResponse{}
	dash.Dashboard.Title = "EMS"
	dash.Dashboard.Panels = []panel{{
		ID: 1, Type: "stat", Title: "额定功率", Datasource: json.RawMessage(`{"type":"influxdb","uid":"ds-1"}`),
		Targets: []target{{RefID: "A", Query: `from(bucket:"${bucket}")`}},
	}}

	client := newClient(t, "example.com")
	plans := client.buildQueries(dash, &PanelLink{DashboardUID: "abc", Vars: map[string][]string{"bucket": {"ems"}}}, "")
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	if datasourceType(plans[0].request.Datasource) != "influxdb" {
		t.Fatalf("panel datasource should be inherited: %s", plans[0].request.Datasource)
	}
}

func TestBuildQueriesSkipsExpressionTargets(t *testing.T) {
	dash := &dashboardResponse{}
	dash.Dashboard.Panels = []panel{{
		ID: 1, Type: "stat", Title: "表达式面板",
		Targets: []target{{
			RefID:      "C",
			Type:       "math",
			Expression: "$A * 2",
			Datasource: json.RawMessage(`{"type":"__expr__","uid":"__expr__"}`),
		}},
	}}

	client := newClient(t, "example.com")
	if plans := client.buildQueries(dash, &PanelLink{DashboardUID: "abc", Vars: map[string][]string{}}, ""); len(plans) != 0 {
		t.Fatalf("__expr__ targets cannot run standalone, got %d plans", len(plans))
	}
}

func TestBuildQueriesHonorsPanelID(t *testing.T) {
	dash := &dashboardResponse{}
	dash.Dashboard.Panels = []panel{
		{ID: 1, Title: "A", Datasource: json.RawMessage(`{"type":"influxdb","uid":"d"}`), Targets: []target{{RefID: "A", Query: "q1"}}},
		{ID: 2, Title: "B", Datasource: json.RawMessage(`{"type":"influxdb","uid":"d"}`), Targets: []target{{RefID: "A", Query: "q2"}}},
	}

	client := newClient(t, "example.com")
	plans := client.buildQueries(dash, &PanelLink{DashboardUID: "abc", PanelID: 2, Vars: map[string][]string{}}, "")
	if len(plans) != 1 || !strings.Contains(plans[0].source, "q2") {
		t.Fatalf("viewPanel should restrict panels, got %#v", plans)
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
	prev := -1
	for _, p := range picked {
		if p.order < prev {
			t.Fatalf("picked panels are not in original order: %#v", picked)
		}
		prev = p.order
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

func TestUnitLabelNormalizesCommonUnits(t *testing.T) {
	cases := map[string]string{"kwatt": "kW", "kwatth": "kWh", "celsius": "°C", "percent": "%", "short": "", "": ""}
	for in, want := range cases {
		if got := unitLabel(in); got != want {
			t.Fatalf("unitLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatNumberTrimsFloatNoise(t *testing.T) {
	cases := map[float64]string{
		1:                 "1",
		0:                 "0",
		21.79499931335449: "21.795",
		0.004166666666:    "0.00416667",
		200.8500000000000: "200.85",
		-0.200000000001:   "-0.2",
	}
	for in, want := range cases {
		if got := formatNumber(in); got != want {
			t.Fatalf("formatNumber(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestDuplicateFieldNamesGetSuffix(t *testing.T) {
	server := fakeGrafana(t, func(w http.ResponseWriter, r *http.Request, body dsQueryBody) {
		refID := body.Queries[0].RefID
		twoFrames := []map[string]any{}
		for i := 0; i < 2; i++ {
			twoFrames = append(twoFrames, map[string]any{
				"schema": map[string]any{"fields": []map[string]any{
					{"name": "_time", "type": "time"},
					{"name": "IGBT温度", "type": "number"},
				}},
				"data": map[string]any{"values": [][]any{
					{1796010000000},
					{float64(20 + i)},
				}},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": map[string]any{
			refID: map[string]any{"status": 200, "frames": twoFrames},
		}})
	})
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	evidence, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", "")
	if err != nil {
		t.Fatalf("Evidence returned error: %v", err)
	}
	fact := strings.Join(evidence.Facts, "\n")
	if !strings.Contains(fact, "IGBT温度#2") {
		t.Fatalf("duplicate field names should be disambiguated:\n%s", fact)
	}
}

func TestEvidenceNotesListCoveredPanels(t *testing.T) {
	server := fakeGrafana(t, func(w http.ResponseWriter, r *http.Request, body dsQueryBody) {
		refIDs := []string{body.Queries[0].RefID, body.Queries[1].RefID}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": panelResults(refIDs)})
	})
	defer server.Close()

	client := newClient(t, "127.0.0.1")
	host := strings.TrimPrefix(server.URL, "http://")
	evidence, err := client.Evidence(context.Background(), "http://"+host+"/d/abc/x", "")
	if err != nil {
		t.Fatalf("Evidence returned error: %v", err)
	}
	if !strings.Contains(evidence.Notes, "覆盖面板：") {
		t.Fatalf("covered panels must be listed: %s", evidence.Notes)
	}
}

func TestEvidenceKeepsPCSFaultBeyondFirstFourFields(t *testing.T) {
	var f frame
	if err := json.Unmarshal([]byte(`{"schema":{"fields":[{"name":"Time","type":"time"},{"name":"online0"},{"name":"online1"},{"name":"onoff0"},{"name":"onoff1"},{"name":"BUS不平衡 - 0#"},{"name":"电池电压低(软件) - 1#"}]},"data":{"values":[[1796034000000],[1],[1],[0],[0],[1],[1]]}}`), &f); err != nil {
		t.Fatal(err)
	}
	plan := queryPlan{panel: "PCS 状态"}
	evidence := buildEvidence("EMS", &PanelLink{DashboardUID: "test"}, []queryPlan{plan}, []queryOutcome{{plan: plan, frames: []frame{f}}}, nil, nil, "Grafana API 实取")
	if len(evidence.Table) != 6 {
		t.Fatalf("lost PCS fields: %+v", evidence.Table)
	}
	if !strings.Contains(strings.Join(evidence.Facts, " "), "电池电压低") {
		t.Fatalf("lost alarm fact: %+v", evidence.Facts)
	}
}

func TestPCSIdentityAndFaultQueriesHaveBudgetPriority(t *testing.T) {
	var dash dashboardResponse
	if err := json.Unmarshal([]byte(`{"dashboard":{"panels":[{"id":1,"title":"CPU","targets":[{"query":"cpu","datasource":{"type":"influxdb","uid":"ds"}}]},{"id":2,"title":"PCS","panels":[{"id":3,"title":"型号","targets":[{"query":"model","datasource":{"type":"influxdb","uid":"ds"}}]},{"id":4,"title":"状态","targets":[{"query":"fault","datasource":{"type":"influxdb","uid":"ds"}}]}]}]}}`), &dash); err != nil {
		t.Fatal(err)
	}
	c := New(config.GrafanaConfig{MaxPanels: 2, MaxQueries: 2, AllowedHosts: []string{"example.com"}})
	plans := c.buildQueries(&dash, &PanelLink{Vars: map[string][]string{}}, "CPU开机失败")
	if len(plans) != 2 {
		t.Fatalf("plans: %+v", plans)
	}
	for _, p := range plans {
		if !strings.Contains(p.panel, "PCS") {
			t.Fatalf("PCS starved: %+v", plans)
		}
	}
}

func TestBuildQueriesIncludesRawPCSWords(t *testing.T) {
	var dash dashboardResponse
	err := json.Unmarshal([]byte(`{"dashboard":{"panels":[{"id":1,"title":"PCS","panels":[{"id":2,"title":"型号","targets":[{"query":"from(bucket: \"${bucket}\") |> range(start: v.timeRangeStart, stop: v.timeRangeStop) |> filter(fn:(r)=>r.deviceId==\"${deviceId}\" and r._field==\"pcs_{i}_type_model\") |> last() |> keep(columns: [\"_value\"])","datasource":{"type":"influxdb","uid":"ds"}}]}]}]}}`), &dash)
	if err != nil {
		t.Fatal(err)
	}
	plans := newClient(t, "example.com").buildQueries(&dash, &PanelLink{Vars: map[string][]string{"bucket": {"ems"}, "deviceId": {"device-a"}}}, "PCS故障")
	if len(plans) != 2 {
		t.Fatalf("missing raw plan: %+v", plans)
	}
	raw := plans[1]
	if raw.panel != "PCS 原始故障/告警字" || !strings.Contains(raw.source, "fault_bit_") || !strings.Contains(raw.source, "device-a") || strings.Contains(raw.source, "keep(columns") || strings.Contains(raw.source, "last()") {
		t.Fatal(raw.source)
	}
}
