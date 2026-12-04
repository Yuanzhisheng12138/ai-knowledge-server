package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/db"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
)

func TestGrafanaBindingManagementIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" || testing.Short() {
		t.Skip("TEST_DATABASE_URL required")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, dsn, db.Options{MaxOpenConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(database)
	tx := database.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()

	owner, member, kb := uuid.New(), uuid.New(), uuid.New()
	for _, user := range []uuid.UUID{owner, member} {
		if err := tx.Exec("INSERT INTO users(id, username, password_hash) VALUES(?, ?, 'x')", user, "test-"+user.String()).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Exec("INSERT INTO knowledge_bases(id, name, owner_id) VALUES(?, 'grafana-test', ?)", kb, owner).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Exec("INSERT INTO knowledge_base_members(knowledge_base_id, user_id) VALUES (?, ?)", kb, member).Error; err != nil {
		t.Fatal(err)
	}

	var allEmpty atomic.Bool
	toolServer := mcp.NewServer(&mcp.Implementation{Name: "grafana-preview-fixture"}, nil)
	type panelRequest struct {
		QueryIndex   int               `json:"queryIndex"`
		DashboardUID string            `json:"dashboardUid"`
		PanelIDs     []int             `json:"panelIds"`
		Start        string            `json:"start"`
		End          string            `json:"end"`
		Variables    map[string]string `json:"variables"`
	}
	mcp.AddTool(toolServer, &mcp.Tool{Name: "run_panel_query"}, func(_ context.Context, _ *mcp.CallToolRequest, req panelRequest) (*mcp.CallToolResult, map[string]any, error) {
		payload := `{"dashboardUid":"pcs","results":{"7":{"panelTitle":"PCS 功率","datasourceType":"influxdb","results":{"rawFrames":[{"schema":{"fields":[{"name":"time","type":"time"},{"name":"有功功率","unit":"kW"}]},"data":{"values":[[1000,2000],[1,2]]}}]}}}}`
		if req.QueryIndex == 1 || allEmpty.Load() {
			payload = `{"dashboardUid":"pcs","results":{"7":{"panelTitle":"PCS 功率","datasourceType":"influxdb","results":{"rawFrames":[]}}}}`
		}
		var result map[string]any
		err := json.Unmarshal([]byte(payload), &result)
		return nil, result, err
	})
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return toolServer }, &mcp.StreamableHTTPOptions{Stateless: true})
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/dashboards/uid/pcs" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"dashboard":{"title":"PCS","panels":[{"id":7,"title":"PCS 功率","targets":[{"refId":"A"},{"refId":"B"},{"refId":"hidden","hide":true}]}]}}`))
			return
		}
		transport.ServeHTTP(w, r)
	}))
	defer endpoint.Close()
	base := endpoint.URL + "/d/pcs/pcs?orgId=1&viewPanel=7&var-bucket=readings&var-deviceId=test"
	configured, err := json.Marshal([]map[string]string{{"knowledge_base_id": kb.String(), "url": base}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.GrafanaConfig{MCPURL: endpoint.URL, MCPScopes: string(configured), AllowedHosts: []string{"127.0.0.1"}, TimeoutSeconds: 5}
	client, err := grafana.NewMCP(cfg, grafana.New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Deps: Deps{DB: tx, Knowledge: knowledge.NewService(tx), GrafanaMCP: client, Log: zerolog.Nop()}}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(ctxUserID, uuid.MustParse(c.Request.Header.Get("Test-User"))) })
	r.GET("/:id", s.grafanaTargets)
	r.POST("/:id", s.createGrafanaTarget)
	r.POST("/:id/test", s.testGrafanaTarget)
	r.PUT("/:id/:alias", s.updateGrafanaTarget)
	r.DELETE("/:id/:alias", s.deleteGrafanaTarget)

	call := func(user uuid.UUID, method, alias, body string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		path := "/" + kb.String()
		if alias != "" {
			path += "/" + url.PathEscape(alias)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Test-User", user.String())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != wantStatus {
			t.Fatalf("%s %s status=%d want=%d, body=%s", method, alias, w.Code, wantStatus, w.Body.String())
		}
		return w
	}
	emptyList := call(owner, http.MethodGet, "", "", http.StatusOK).Body.String()
	if !strings.Contains(emptyList, `"can_manage":true`) || !strings.Contains(emptyList, `"items":[]`) {
		t.Fatalf("scope without fixed panels must allow management: %s", emptyList)
	}
	body := `{"alias":"有功功率","url":"` + strings.Replace(base, "viewPanel=7", "viewPanel=8", 1) + `","query_index":2,"fixed_vars":[]}`
	previewBody := `{"url":"` + base + `","query_index":0,"window_minutes":60}`
	call(member, http.MethodPost, "test", previewBody, http.StatusForbidden)
	call(owner, http.MethodPost, "test", strings.Replace(previewBody, "deviceId=test", "deviceId=other", 1), http.StatusBadRequest)
	preview := call(owner, http.MethodPost, "test", previewBody, http.StatusOK).Body.String()
	if !strings.Contains(preview, `"last":"2"`) || !strings.Contains(preview, `"samples":"2"`) || !strings.Contains(preview, `"unit":"kW"`) || !strings.Contains(preview, `"ref":"B","status":"empty"`) || strings.Contains(preview, "hidden") {
		t.Fatalf("unexpected preview %s", preview)
	}
	allEmpty.Store(true)
	noData := call(owner, http.MethodPost, "test", previewBody, http.StatusOK).Body.String()
	allEmpty.Store(false)
	if !strings.Contains(noData, `"status":"empty"`) {
		t.Fatalf("unexpected empty preview %s", noData)
	}
	afterPreview := call(owner, http.MethodGet, "", "", http.StatusOK).Body.String()
	if !strings.Contains(afterPreview, `"items":[]`) {
		t.Fatalf("preview unexpectedly saved a binding: %s", afterPreview)
	}
	call(member, http.MethodPost, "", body, http.StatusForbidden)
	call(owner, http.MethodPost, "", body, http.StatusNoContent)
	call(owner, http.MethodPost, "", body, http.StatusConflict)
	call(owner, http.MethodPost, "", strings.Replace(strings.Replace(body, "有功功率", "invalid", 1), "deviceId=test", "deviceId=other", 1), http.StatusBadRequest)

	memberList := call(member, http.MethodGet, "", "", http.StatusOK).Body.String()
	if !strings.Contains(memberList, "有功功率") || strings.Contains(memberList, base) || !strings.Contains(memberList, `"can_manage":false`) {
		t.Fatalf("unexpected member list %s", memberList)
	}
	ownerList := call(owner, http.MethodGet, "", "", http.StatusOK).Body.String()
	if !strings.Contains(ownerList, `"can_manage":true`) || !strings.Contains(ownerList, `"editable":true`) {
		t.Fatalf("unexpected owner list %s", ownerList)
	}
	call(owner, http.MethodPut, "有功功率", strings.Replace(body, `"query_index":2`, `"query_index":0`, 1), http.StatusNoContent)
	target, ok, err := s.findGrafanaTarget(ctx, kb, "有功功率")
	if err != nil || !ok || target.QueryIndex != 0 {
		t.Fatalf("updated target lookup = %v, %v, %v", target, ok, err)
	}
	if strings.Contains(target.URL, "deviceId") || !strings.Contains(target.URL, "var-bucket=readings") {
		t.Fatalf("unexpected saved template %s", target.URL)
	}
	source := strings.Replace(base, "viewPanel=7", "viewPanel=8", 1)
	matched, _, err := s.resolveChatGrafana(ctx, member, kb, grafana.MCPTarget{}, source, nil)
	if err != nil || len(matched) != 1 || matched[0].Alias != target.Alias || !strings.Contains(matched[0].URL, "var-deviceId=test") {
		t.Fatalf("failed matching pasted Grafana link: %v, %v", matched, err)
	}
	if _, _, err := s.resolveChatGrafana(ctx, member, kb, target, strings.Replace(source, "deviceId=test", "deviceId=other", 1), nil); err == nil {
		t.Fatal("unapproved device was accepted")
	}
	call(member, http.MethodDelete, "有功功率", "", http.StatusForbidden)
	call(owner, http.MethodDelete, "有功功率", "", http.StatusNoContent)
	_, ok, err = s.findGrafanaTarget(ctx, kb, "有功功率")
	if err != nil || ok {
		t.Fatalf("deleted target still available: exists=%v err=%v", ok, err)
	}
}
