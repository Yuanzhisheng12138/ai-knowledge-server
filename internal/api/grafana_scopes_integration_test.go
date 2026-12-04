package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/db"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestGrafanaScopesCanBeReusedOnlyByOwner(t *testing.T) {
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
	owner, other := uuid.New(), uuid.New()
	first, second, foreign := uuid.New(), uuid.New(), uuid.New()
	for _, user := range []uuid.UUID{owner, other} {
		if err := tx.Exec("INSERT INTO users(id, username, password_hash) VALUES (?, ?, 'x')", user, "scope-"+user.String()).Error; err != nil {
			t.Fatal(err)
		}
	}
	for id, user := range map[uuid.UUID]uuid.UUID{first: owner, second: owner, foreign: other} {
		if err := tx.Exec("INSERT INTO knowledge_bases(id, name, owner_id) VALUES (?, ?, ?)", id, "scope-"+id.String(), user).Error; err != nil {
			t.Fatal(err)
		}
	}
	source := model.KnowledgeBaseGrafanaScope{ID: uuid.New(), KnowledgeBaseID: first, DashboardURL: "https://grafana.example/d/pcs/ems?orgId=1&var-deviceId=dev"}
	otherSource := model.KnowledgeBaseGrafanaScope{ID: uuid.New(), KnowledgeBaseID: foreign, DashboardURL: "https://grafana.example/d/pcs/ems?orgId=1&var-deviceId=other"}
	for _, grant := range []model.KnowledgeBaseGrafanaScope{source, otherSource} {
		if err := tx.Create(&grant).Error; err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.GrafanaConfig{MCPURL: "http://localhost:8000/mcp", AllowedHosts: []string{"grafana.example"}}
	client, err := grafana.NewMCP(cfg, grafana.New(cfg))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Deps: Deps{DB: tx, Knowledge: knowledge.NewService(tx), GrafanaMCP: client, Log: zerolog.Nop()}}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(ctxUserID, uuid.MustParse(c.Request.Header.Get("Test-User"))) })
	r.GET("/:id/targets", s.grafanaTargets)
	r.GET("/:id/scopes", s.listGrafanaScopes)
	r.POST("/:id/scopes", s.addGrafanaScope)
	r.DELETE("/:id/scopes/:scopeID", s.deleteGrafanaScope)
	call := func(user uuid.UUID, method, path string, input any, want int) string {
		t.Helper()
		data, _ := json.Marshal(input)
		req := httptest.NewRequest(method, "/"+second.String()+path, strings.NewReader(string(data)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Test-User", user.String())
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s %s = %d want %d, %s", method, path, resp.Code, want, resp.Body.String())
		}
		return resp.Body.String()
	}
	info := call(owner, http.MethodGet, "/targets", nil, 200)
	if !strings.Contains(info, `"can_configure":true`) || !strings.Contains(info, `"can_manage":false`) {
		t.Fatalf("unconfigured response %s", info)
	}
	list := call(owner, http.MethodGet, "/scopes", nil, 200)
	if !strings.Contains(list, source.ID.String()) || strings.Contains(list, otherSource.ID.String()) {
		t.Fatalf("incorrect scope visibility %s", list)
	}
	call(other, http.MethodPost, "/scopes", map[string]uuid.UUID{"source_id": otherSource.ID}, 403)
	call(owner, http.MethodPost, "/scopes", map[string]uuid.UUID{"source_id": otherSource.ID}, 404)
	added := call(owner, http.MethodPost, "/scopes", map[string]uuid.UUID{"source_id": source.ID}, 201)
	var result model.KnowledgeBaseGrafanaScope
	if err := json.Unmarshal([]byte(added), &result); err != nil || result.DashboardURL != source.DashboardURL {
		t.Fatalf("wrong scope %s, %v", added, err)
	}
	if info := call(owner, http.MethodGet, "/targets", nil, 200); !strings.Contains(info, `"can_manage":true`) {
		t.Fatalf("grant not loaded %s", info)
	}
	if client.HasScope(second) {
		t.Fatal("scope was leaked into the shared client")
	}
	call(owner, http.MethodDelete, "/scopes/"+result.ID.String(), nil, 204)
	if info := call(owner, http.MethodGet, "/targets", nil, 200); !strings.Contains(info, `"can_manage":false`) {
		t.Fatalf("removed grant still active %s", info)
	}
}
