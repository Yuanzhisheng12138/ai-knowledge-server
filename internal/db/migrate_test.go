package db

import (
	"os"
	"strings"
	"testing"
)

func TestSplitInitMigration(t *testing.T) {
	data, err := os.ReadFile("../../migrations/0001_init.up.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}

	statements := splitStatements(string(data))
	if len(statements) < 10 {
		t.Fatalf("expected at least 10 statements, got %d", len(statements))
	}
	for i, stmt := range statements {
		if strings.HasPrefix(strings.TrimSpace(stmt), "--") {
			t.Fatalf("statement %d still contains a comment: %q", i, stmt)
		}
	}

	joined := strings.Join(statements, ";")
	for _, want := range []string{
		"CREATE EXTENSION IF NOT EXISTS vector",
		"CREATE TABLE IF NOT EXISTS users",
		"CREATE TABLE IF NOT EXISTS document_chunks",
		"USING hnsw",
		"vector(1536)",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("migration does not contain %q", want)
		}
	}
}
