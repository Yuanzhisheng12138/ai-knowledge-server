package document

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

func TestHTTPParserUsesContractPath(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("form file: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		defer file.Close()
		if header.Filename != "guide.txt" {
			t.Errorf("filename = %q", header.Filename)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ParseResult{
			Document: ParsedDocument{Filename: "guide.txt", PageCount: 1, SizeBytes: 5},
			Blocks:   []Block{{Type: "paragraph", Page: 1, Text: "hello"}},
		})
	}))
	defer server.Close()

	parser := NewHTTPParser(config.ParserConfig{BaseURL: server.URL, TimeoutSeconds: 5})
	result, err := parser.Parse(context.Background(), "guide.txt", strings.NewReader("hello"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if gotPath != "/api/v1/parse" {
		t.Fatalf("path = %q, want /api/v1/parse", gotPath)
	}
	if len(result.Blocks) != 1 || result.Blocks[0].Text != "hello" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestHTTPParserHandlesBaseURLWithVersion(t *testing.T) {
	parser := NewHTTPParser(config.ParserConfig{BaseURL: "http://localhost:8090/api/v1/"})
	if got, want := parser.parseURL(), "http://localhost:8090/api/v1/parse"; got != want {
		t.Fatalf("parseURL = %q, want %q", got, want)
	}
}
