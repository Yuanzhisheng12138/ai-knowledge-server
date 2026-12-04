package grafana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPReadsInfluxFramesForConfiguredKnowledgeBase(t *testing.T) {
	type args struct {
		DashboardUID string            `json:"dashboardUid"`
		PanelIDs     []int             `json:"panelIds"`
		QueryIndex   int               `json:"queryIndex"`
		Start        string            `json:"start"`
		End          string            `json:"end"`
		Variables    map[string]string `json:"variables"`
	}
	received := make(chan args, 1)
	server := mcp.NewServer(&mcp.Implementation{Name: "grafana-fixture", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "run_panel_query"}, func(_ context.Context, _ *mcp.CallToolRequest, params args) (*mcp.CallToolResult, any, error) {
		received <- params
		var evidence map[string]any
		if err := json.Unmarshal([]byte(`{"dashboardUid":"pcs","results":{"7":{"panelTitle":"PCS 状态","datasourceType":"influxdb","results":{"rawFrames":[{"schema":{"fields":[{"name":"time","type":"time"},{"name":"fault_bit_0","labels":{"deviceIndex":"3"}}]},"data":{"values":[[1767261600100,1767261600200,1767261600300],[2,null,3]]}}]}}}}`), &evidence); err != nil {
			return nil, nil, err
		}
		return nil, evidence, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()

	kb := uuid.New()
	targetJSON, err := json.Marshal([]MCPTarget{{
		Alias: "pcs-3", KnowledgeID: kb, URL: "https://grafana.example/d/pcs/pcs?viewPanel=7&var-deviceId=dev3&from=1767261600000&to=1767265200000", QueryIndex: 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.GrafanaConfig{
		AllowedHosts: []string{"grafana.example"}, MCPURL: httpServer.URL, MCPToken: "test-token",
		MCPTargets: string(targetJSON), TimeoutSeconds: 3,
	}
	client, err := NewMCP(cfg, New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := client.Target(uuid.New(), "pcs-3"); ok {
		t.Fatal("unexpected cross-knowledge-base target")
	}
	target, ok := client.Target(kb, "pcs-3")
	if !ok {
		t.Fatal("configured target missing")
	}
	evidence, source, err := client.Evidence(context.Background(), target, 0)
	if err != nil {
		t.Fatal(err)
	}
	params := <-received
	if params.DashboardUID != "pcs" || len(params.PanelIDs) != 1 || params.PanelIDs[0] != 7 ||
		params.QueryIndex != 1 || params.Variables["deviceId"] != "dev3" || params.Start >= params.End {
		t.Fatalf("unexpected MCP arguments: %#v", params)
	}
	if !strings.Contains(source, "var-deviceId=dev3") || !strings.Contains(source, "from=") ||
		!strings.Contains(evidence.Notes, "Grafana MCP") || len(evidence.Table) != 1 {
		t.Fatalf("unexpected evidence: %#v", evidence)
	}
	row := evidence.Table[0]
	if row["最小"] != "2" || row["最后值"] != "3" || row["样本数"] != "2" || row["字段"] != "fault_bit_0 - 3#" {
		t.Fatalf("missing sample must not become zero: %#v", row)
	}
	if len(evidence.Curves) != 1 || len(evidence.CurveFacts) != 1 || len(evidence.Curves[0].Samples) != 2 ||
		evidence.Curves[0].Samples[1].TimeMS != 1767261600300 {
		t.Fatalf("MCP timestamps and loss of the null sample: %+v", evidence.Curves)
	}
}

func TestManagedMCPBindingCannotExpandApprovedScope(t *testing.T) {
	kb := uuid.New()
	base := "https://grafana.example/d/pcs/pcs?orgId=1&viewPanel=7&var-deviceId=dev3"
	entries, err := json.Marshal([]MCPTarget{{KnowledgeID: kb, Alias: "approved", URL: base}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.GrafanaConfig{
		AllowedHosts: []string{"grafana.example", "other.example"},
		MCPURL:       "http://localhost:8000/mcp", MCPTargets: string(entries), TimeoutSeconds: 3,
	}
	client, err := NewMCP(cfg, New(cfg))
	if err != nil {
		t.Fatal(err)
	}

	if err := client.ValidateManagedPanel(MCPTarget{KnowledgeID: kb, URL: strings.Replace(base, "&var-deviceId=dev3", "", 1)}); err == nil {
		t.Fatal("a template without device context must not be executed directly")
	}

	for _, tc := range []struct {
		name       string
		id         uuid.UUID
		alias, url string
		wantValid  bool
	}{
		{"same device, other panel", kb, "power", strings.Replace(base, "viewPanel=7", "viewPanel=242", 1), true},
		{"different dashboard", kb, "power", strings.Replace(base, "/d/pcs/", "/d/other/", 1), false},
		{"different device", kb, "power", strings.Replace(base, "dev3", "dev4", 1), false},
		{"device omitted from template", kb, "power", strings.Replace(base, "&var-deviceId=dev3", "", 1), true},
		{"different organization", kb, "power", strings.Replace(base, "orgId=1", "orgId=2", 1), false},
		{"different host", kb, "power", strings.Replace(base, "grafana.example", "other.example", 1), false},
		{"different knowledge base", uuid.New(), "power", base, false},
		{"reserved deploy alias", kb, "approved", base, false},
		{"no panel", kb, "power", strings.Replace(base, "&viewPanel=7", "", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := client.ValidateManagedTarget(MCPTarget{KnowledgeID: tc.id, Alias: tc.alias, URL: tc.url, QueryIndex: 2})
			if (err == nil) != tc.wantValid {
				t.Fatalf("valid = %v, want %v, err = %v", err == nil, tc.wantValid, err)
			}
		})
	}
}

func TestAnonymousGrafanaUsesTrustedOriginWithoutKnowledgeBaseGrant(t *testing.T) {
	cfg := config.GrafanaConfig{
		MCPURL:          "http://localhost:8000/mcp",
		MCPAnonymousURL: "https://grafana.example?orgId=1",
		AllowedHosts:    []string{"grafana.example", "grafana-other.example"},
	}
	client, err := NewMCP(cfg, New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	kb := uuid.New()
	link := "https://grafana.example/d/pcs/ems?orgId=1&viewPanel=7&var-deviceId=pcs-1"
	if !client.HasScope(kb) || client.ValidateManagedPanel(MCPTarget{KnowledgeID: kb, URL: link}) != nil {
		t.Fatal("anonymous Grafana should not require a knowledge base scope")
	}
	for _, raw := range []string{
		strings.Replace(link, "grafana.example", "grafana-other.example", 1),
		strings.Replace(link, "orgId=1", "orgId=2", 1),
		link + "&var-deviceId=other",
		strings.Replace(link, "pcs-1", "pcs-1%22", 1),
	} {
		if err := client.ValidateManagedPanel(MCPTarget{KnowledgeID: kb, URL: raw}); err == nil {
			t.Errorf("unsafe anonymous scope accepted: %s", raw)
		}
	}
	cfg.MCPUpstreamAuth = true
	restricted, err := NewMCP(cfg, New(cfg))
	if err != nil || restricted.HasScope(kb) {
		t.Fatalf("authenticated upstream must not allow anonymous mode: %v", err)
	}
}
