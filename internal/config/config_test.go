package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLoadEnvOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://test:test@localhost:5432/test")
	t.Setenv("SERVER_PORT", "9090")
	t.Setenv("EMBEDDING_DIM", "768")
	t.Setenv("JWT_SECRET", "test-secret")
	t.Setenv("TASK_POLL_INTERVAL_SECONDS", "5")

	cfg, err := Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Database.URL != "postgres://test:test@localhost:5432/test" {
		t.Fatalf("unexpected database url: %s", cfg.Database.URL)
	}
	if cfg.Server.Port != 9090 {
		t.Fatalf("unexpected port: %d", cfg.Server.Port)
	}
	if cfg.Embedding.Dim != 768 {
		t.Fatalf("unexpected embedding dim: %d", cfg.Embedding.Dim)
	}
	if cfg.JWT.Secret != "test-secret" || cfg.JWTSecretGenerated {
		t.Fatalf("unexpected jwt config: %+v", cfg.JWT)
	}
	if got := cfg.TaskPollInterval(); got != 5*time.Second {
		t.Fatalf("unexpected poll interval: %s", got)
	}
}

func TestLoadGeneratesEphemeralJWTSecret(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://test:test@localhost:5432/test")
	t.Setenv("JWT_SECRET", "")

	cfg, err := Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.JWT.Secret == "" {
		t.Fatal("expected generated jwt secret")
	}
	if !cfg.JWTSecretGenerated {
		t.Fatal("expected JWTSecretGenerated to be true")
	}
}

func TestValidateRejectsInvalidDimension(t *testing.T) {
	cfg := Default()
	cfg.Embedding.Dim = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error")
	}
}

func boolPtr(v bool) *bool { return &v }

func TestS3ConfigNormalizeEndpoint(t *testing.T) {
	tests := []struct {
		name         string
		endpoint     string
		useSSL       *bool
		wantEndpoint string
		wantSecure   bool
		wantErr      string
	}{
		{name: "host and port", endpoint: "minio:9000", wantEndpoint: "minio:9000"},
		{name: "http scheme", endpoint: "http://minio:9000", wantEndpoint: "minio:9000"},
		{name: "https scheme", endpoint: "https://minio:9000", wantEndpoint: "minio:9000", wantSecure: true},
		{name: "trailing slash", endpoint: "https://minio:9000/", wantEndpoint: "minio:9000", wantSecure: true},
		{name: "path dropped", endpoint: "http://minio:9000/some/path/", wantEndpoint: "minio:9000"},
		{name: "host with trailing slash", endpoint: "minio:9000/", wantEndpoint: "minio:9000"},
		{name: "whitespace trimmed", endpoint: "  http://minio:9000  ", wantEndpoint: "minio:9000"},
		{name: "explicit false overrides https", endpoint: "https://minio:9000", useSSL: boolPtr(false), wantEndpoint: "minio:9000", wantSecure: false},
		{name: "explicit true overrides http", endpoint: "http://minio:9000", useSSL: boolPtr(true), wantEndpoint: "minio:9000", wantSecure: true},
		{name: "explicit true without scheme", endpoint: "minio:9000", useSSL: boolPtr(true), wantEndpoint: "minio:9000", wantSecure: true},
		{name: "unsupported scheme", endpoint: "ftp://minio:9000", wantErr: "unsupported scheme"},
		{name: "missing host", endpoint: "http://", wantErr: "has no host"},
		{name: "empty endpoint", endpoint: "", wantErr: "empty"},
		{name: "credentials", endpoint: "http://user:pass@minio:9000", wantErr: "must not contain credentials"},
		{name: "invalid port", endpoint: "http://minio:abc", wantErr: "parse endpoint"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := S3Config{Endpoint: tc.endpoint, UseSSL: tc.useSSL}
			gotEndpoint, gotSecure, err := cfg.NormalizeEndpoint()

			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotEndpoint != tc.wantEndpoint {
				t.Fatalf("endpoint = %q, want %q", gotEndpoint, tc.wantEndpoint)
			}
			if gotSecure != tc.wantSecure {
				t.Fatalf("secure = %v, want %v", gotSecure, tc.wantSecure)
			}
		})
	}
}

func TestLoadS3UseSSLExplicitEnv(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://test:test@localhost:5432/test")
	t.Setenv("S3_ENDPOINT", "https://minio:9000")
	t.Setenv("S3_BUCKET", "bucket")
	t.Setenv("S3_USE_SSL", "false")

	cfg, err := Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	endpoint, secure, err := cfg.S3.NormalizeEndpoint()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if endpoint != "minio:9000" || secure {
		t.Fatalf("endpoint = %q, secure = %v; want minio:9000/false", endpoint, secure)
	}
}

func TestValidateRejectsInvalidS3Endpoint(t *testing.T) {
	cfg := Default()
	cfg.S3.Endpoint = "ftp://minio:9000"
	cfg.S3.Bucket = "bucket"
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "invalid S3_ENDPOINT") {
		t.Fatalf("err = %v, want invalid S3_ENDPOINT", err)
	}
}

func TestLoadS3UseSSLFromYAML(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.yaml"
	content := []byte(`
database:
  url: postgres://test:test@localhost:5432/test
s3:
  endpoint: https://minio:9000
  bucket: bucket
  use_ssl: false
`)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// 隔离宿主环境变量，确保断言的是 YAML 行为。
	t.Setenv("S3_ENDPOINT", "https://minio:9000")
	t.Setenv("S3_BUCKET", "bucket")
	t.Setenv("S3_USE_SSL", "")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.S3.UseSSL == nil || *cfg.S3.UseSSL {
		t.Fatalf("expected explicit use_ssl=false from YAML, got %+v", cfg.S3.UseSSL)
	}
	_, secure, err := cfg.S3.NormalizeEndpoint()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if secure {
		t.Fatal("explicit use_ssl=false should override https scheme")
	}
}

func TestLLMAPIStyleDefaultAndNormalization(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://test:test@localhost:5432/test")
	t.Setenv("LLM_API_STYLE", "")

	cfg, err := Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.LLM.APIStyle != LLMAPIStyleChat {
		t.Fatalf("default api style = %q, want %q", cfg.LLM.APIStyle, LLMAPIStyleChat)
	}

	t.Setenv("LLM_API_STYLE", "  RESPONSES ")
	cfg, err = Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.LLM.APIStyle != LLMAPIStyleResponses {
		t.Fatalf("api style = %q, want %q", cfg.LLM.APIStyle, LLMAPIStyleResponses)
	}
}

func TestLoadRejectsInvalidLLMAPIStyle(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://test:test@localhost:5432/test")
	t.Setenv("LLM_API_STYLE", "grpc")

	_, err := Load(t.TempDir() + "/missing.yaml")
	if err == nil || !strings.Contains(err.Error(), "invalid LLM_API_STYLE") {
		t.Fatalf("err = %v, want invalid LLM_API_STYLE", err)
	}
}

func TestLoadLLMAPIStyleFromYAML(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.yaml"
	content := []byte(`
database:
  url: postgres://test:test@localhost:5432/test
llm:
  base_url: http://llm.local/v1
  api_style: responses
`)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("LLM_API_STYLE", "")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.LLM.APIStyle != LLMAPIStyleResponses {
		t.Fatalf("api style = %q, want %q", cfg.LLM.APIStyle, LLMAPIStyleResponses)
	}
}

func TestS3AutoCreateBucketConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://test:test@localhost:5432/test")
	t.Setenv("S3_AUTO_CREATE_BUCKET", "")

	cfg, err := Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if !cfg.S3.AutoCreateBucket {
		t.Fatal("auto_create_bucket should default to true")
	}

	t.Setenv("S3_AUTO_CREATE_BUCKET", "false")
	cfg, err = Load(t.TempDir() + "/missing.yaml")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.S3.AutoCreateBucket {
		t.Fatal("auto_create_bucket should be false after env override")
	}
}
