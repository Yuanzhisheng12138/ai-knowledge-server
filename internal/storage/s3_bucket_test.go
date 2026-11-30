package storage

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/rs/zerolog"
)

// newBucketTestStore 用 httptest 模拟 S3 端点，返回客户端与日志缓冲。
func newBucketTestStore(t *testing.T, handler http.Handler, autoCreate bool) (*S3Store, *bytes.Buffer) {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	store, err := NewS3(config.S3Config{
		Endpoint:         strings.TrimPrefix(server.URL, "http://"),
		Bucket:           "test-bucket",
		AccessKey:        "access",
		SecretKey:        "secret",
		AutoCreateBucket: autoCreate,
	})
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}

	buf := &bytes.Buffer{}
	return store, buf
}

func testLogger(buf *bytes.Buffer) zerolog.Logger {
	return zerolog.New(buf).Level(zerolog.DebugLevel)
}

func TestEnsureBucketCreatesWhenMissing(t *testing.T) {
	var heads, puts atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			// minio-go 的 BucketExists 通过 GET /{bucket}/?location= 判断。
			heads.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPut:
			puts.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	})

	store, buf := newBucketTestStore(t, handler, true)
	store.EnsureBucket(context.Background(), testLogger(buf))

	if got := heads.Load(); got != 1 {
		t.Fatalf("HEAD requests = %d, want 1", got)
	}
	if got := puts.Load(); got != 1 {
		t.Fatalf("PUT requests = %d, want 1", got)
	}
	if !strings.Contains(buf.String(), "s3 bucket created") {
		t.Fatalf("log does not mention creation: %s", buf.String())
	}
}

func TestEnsureBucketSkipsWhenExists(t *testing.T) {
	var puts atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></LocationConstraint>`))
		case http.MethodHead:
			// minio-go 在确认 location 后再 HEAD 一次校验桶存在。
			w.WriteHeader(http.StatusOK)
		case http.MethodPut:
			puts.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	})

	store, buf := newBucketTestStore(t, handler, true)
	store.EnsureBucket(context.Background(), testLogger(buf))

	if got := puts.Load(); got != 0 {
		t.Fatalf("PUT requests = %d, want 0", got)
	}
	if strings.Contains(buf.String(), `"level":"warn"`) {
		t.Fatalf("unexpected warning: %s", buf.String())
	}
}

func TestEnsureBucketWarnsOnForbiddenCreate(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPut:
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`))
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	})

	store, buf := newBucketTestStore(t, handler, true)
	// 权限不足时不得 panic，也不得阻断启动。
	store.EnsureBucket(context.Background(), testLogger(buf))

	logs := buf.String()
	if !strings.Contains(logs, `"level":"warn"`) {
		t.Fatalf("expected warn log, got: %s", logs)
	}
	if !strings.Contains(logs, "auto-create failed") {
		t.Fatalf("log should explain auto-create failure: %s", logs)
	}
	if !strings.Contains(logs, "Access Denied") && !strings.Contains(logs, "AccessDenied") {
		t.Fatalf("log should include the underlying error: %s", logs)
	}
}

func TestEnsureBucketWarnsWhenCheckFails(t *testing.T) {
	var puts atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusInternalServerError)
		case http.MethodPut:
			puts.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	})

	store, buf := newBucketTestStore(t, handler, true)
	store.EnsureBucket(context.Background(), testLogger(buf))

	if got := puts.Load(); got != 0 {
		t.Fatalf("PUT requests = %d, want 0 when existence check fails", got)
	}
	if !strings.Contains(buf.String(), "existence check failed") {
		t.Fatalf("log should explain the check failure: %s", buf.String())
	}
}

func TestEnsureBucketDisabledByConfig(t *testing.T) {
	var requests atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	})

	store, buf := newBucketTestStore(t, handler, false)
	store.EnsureBucket(context.Background(), testLogger(buf))

	if got := requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0 when auto-create is disabled", got)
	}
	if buf.Len() != 0 {
		t.Fatalf("expected no logs, got: %s", buf.String())
	}
}
