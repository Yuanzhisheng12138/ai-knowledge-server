package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/auth"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func settingsRouter(cfg *config.Config) *gin.Engine {
	cfg.Server.Mode = "release"
	return NewRouter(Deps{
		Config: cfg,
		Log:    zerolog.Nop(),
		Auth:   auth.NewManager("test-secret", time.Hour),
	})
}

func TestModelSettingsRequiresAuth(t *testing.T) {
	cfg := config.Default()
	router := settingsRouter(cfg)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/settings/models", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestModelSettingsReportsEffectiveConfigWithoutSecrets(t *testing.T) {
	cfg := config.Default()
	cfg.LLM = config.LLMConfig{
		BaseURL:  "https://api.example.com/v1",
		APIKey:   "super-secret-key",
		Model:    "deepseek-flash",
		APIStyle: config.LLMAPIStyleChat,
	}
	cfg.Embedding = config.EmbeddingConfig{
		BaseURL: "http://xinference:9997/v1",
		Model:   "bge-m3",
		Dim:     1024,
	}
	cfg.Rerank = config.RerankConfig{BaseURL: "http://xinference:9997/v1", Model: "bge-reranker-v2-m3"}
	router := settingsRouter(cfg)

	manager := auth.NewManager("test-secret", time.Hour)
	token, err := manager.Issue(uuid.New(), "tester")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/settings/models", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	// 密钥绝不能出现在响应里。
	if body := rec.Body.String(); contains(body, "super-secret-key") {
		t.Fatalf("response leaked the API key: %s", body)
	}

	var parsed modelSettingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(parsed.Models) != 4 {
		t.Fatalf("expected 4 model endpoints, got %d", len(parsed.Models))
	}

	byKind := map[string]modelEndpoint{}
	for _, item := range parsed.Models {
		byKind[item.Kind] = item
	}
	if got := byKind["embedding"]; got.Model != "bge-m3" || got.Location != "local" || !got.Configured {
		t.Fatalf("unexpected embedding endpoint: %#v", got)
	}
	if got := byKind["llm"]; got.Model != "deepseek-flash" || got.Location != "external" {
		t.Fatalf("unexpected llm endpoint: %#v", got)
	}
	// URL 只保留 scheme+host，不泄漏路径。
	// 保留 host:port（利于判断本地/外部），但去掉路径与凭证。
	if got := byKind["embedding"].BaseURL; got != "http://xinference:9997" {
		t.Fatalf("endpoint should be sanitized, got %q", got)
	}
	if !parsed.Secrets["LLM_API_KEY"] || parsed.Secrets["EMBEDDING_API_KEY"] {
		t.Fatalf("secret presence flags wrong: %#v", parsed.Secrets)
	}
	if parsed.Retrieval["chunk_tokens"] != cfg.Chunk.SizeTokens {
		t.Fatalf("retrieval params missing: %#v", parsed.Retrieval)
	}
}

func TestModelSettingsFlagsUnconfiguredVision(t *testing.T) {
	cfg := config.Default()
	// 视觉端点会回落到 LLM 配置；LLM 也为空时才真正未配置。
	cfg.LLM = config.LLMConfig{}
	cfg.Vision = config.VisionConfig{}
	router := settingsRouter(cfg)

	manager := auth.NewManager("test-secret", time.Hour)
	token, _ := manager.Issue(uuid.New(), "tester")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/settings/models", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	var parsed modelSettingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, item := range parsed.Models {
		if item.Kind == "vision" && item.Note == "" {
			t.Fatalf("vision endpoint should explain it is unconfigured: %#v", item)
		}
	}
}

func TestSanitizeEndpointStripsCredentialsAndPath(t *testing.T) {
	cases := map[string]string{
		"http://xinference:9997/v1":            "http://xinference:9997",
		"https://user:pass@api.example.com/v1": "https://api.example.com",
		"":                                     "",
		"xinference:9997/v1":                   "xinference:9997",
	}
	for in, want := range cases {
		if got := sanitizeEndpoint(in); got != want {
			t.Fatalf("sanitizeEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEndpointLocationClassifiesLocalAndExternal(t *testing.T) {
	cases := map[string]string{
		"http://xinference:9997/v1": "local",
		"http://127.0.0.1:8080":     "local",
		"https://api.example.com":   "external",
		"":                          "unset",
	}
	for in, want := range cases {
		if got := endpointLocation(in); got != want {
			t.Fatalf("endpointLocation(%q) = %q, want %q", in, got, want)
		}
	}
}

func contains(haystack, needle string) bool {
	return strings.Contains(haystack, needle)
}
