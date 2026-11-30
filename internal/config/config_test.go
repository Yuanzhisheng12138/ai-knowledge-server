package config

import (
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
