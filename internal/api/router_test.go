package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/auth"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func testRouter() *gin.Engine {
	cfg := config.Default()
	cfg.Server.Mode = "release"
	return NewRouter(Deps{
		Config: cfg,
		Log:    zerolog.Nop(),
		Auth:   auth.NewManager("test-secret", time.Hour),
	})
}

func TestHealth(t *testing.T) {
	router := testRouter()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

func TestProtectedRouteRequiresToken(t *testing.T) {
	router := testRouter()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	assertErrorCode(t, rec.Body.Bytes(), CodeUnauthorized)
}

func TestProtectedRouteRejectsInvalidToken(t *testing.T) {
	router := testRouter()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer not-a-token")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	assertErrorCode(t, rec.Body.Bytes(), CodeUnauthorized)
}

func TestProtectedRouteAcceptsValidToken(t *testing.T) {
	deps := Deps{
		Config: func() *config.Config {
			cfg := config.Default()
			cfg.Server.Mode = "release"
			return cfg
		}(),
		Log:  zerolog.Nop(),
		Auth: auth.NewManager("test-secret", time.Hour),
	}
	s := &Server{Deps: deps}

	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.GET("/protected", s.requireAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"user_id": currentUserID(c).String()})
	})

	userID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	token, err := deps.Auth.Issue(userID, "alice")
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["user_id"] != userID.String() {
		t.Fatalf("user_id = %q, want %q", body["user_id"], userID.String())
	}
}

func assertErrorCode(t *testing.T, body []byte, want string) {
	t.Helper()
	var parsed errorBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if parsed.Error.Code != want {
		t.Fatalf("error code = %q, want %q", parsed.Error.Code, want)
	}
}

func TestGrafanaSystemSettingsRoutesRemoved(t *testing.T) {
	router := testRouter()
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			req := httptest.NewRequest(method, "/api/v1/settings/grafana", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", rec.Code)
			}
		})
	}
}
