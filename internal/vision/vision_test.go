package vision

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseEvidenceAcceptsFencedJSON(t *testing.T) {
	raw := "```json\n" + `{
	  "title": "API Gateway p99 latency",
	  "chart_type": "line",
	  "metric": "http_server_p99_latency_ms",
	  "time_range": "last 1h",
	  "anomaly_window": "40-55 minutes ago",
	  "peak_value": "800ms",
	  "threshold": "300ms",
	  "facts": ["p99 超过 SLO 阈值", "峰值出现在 40-55 分钟前"],
	  "promql": ""
	}` + "\n```"

	evidence, err := ParseEvidence(raw)
	if err != nil {
		t.Fatalf("ParseEvidence returned error: %v", err)
	}
	if evidence.Metric != "http_server_p99_latency_ms" {
		t.Fatalf("unexpected metric: %q", evidence.Metric)
	}
	if evidence.PeakValue != "800ms" {
		t.Fatalf("unexpected peak: %q", evidence.PeakValue)
	}
	if len(evidence.Facts) != 2 {
		t.Fatalf("expected 2 facts, got %d", len(evidence.Facts))
	}
}

func TestParseEvidenceIgnoresSurroundingProse(t *testing.T) {
	raw := `图表解析结果如下：{"title":"CPU 使用率","metric":"node_cpu_usage","facts":["api-1 使用率 91.2%"]} 以上。`
	evidence, err := ParseEvidence(raw)
	if err != nil {
		t.Fatalf("ParseEvidence returned error: %v", err)
	}
	if evidence.Title != "CPU 使用率" {
		t.Fatalf("unexpected title: %q", evidence.Title)
	}
}

func TestParseEvidenceKeepsUnlabeledMarkers(t *testing.T) {
	// 图上没有的信息必须保持「未标注」，不能被补成数字。
	evidence, err := ParseEvidence(`{"metric":"memory_usage","peak_value":"未标注","threshold":"未标注"}`)
	if err != nil {
		t.Fatalf("ParseEvidence returned error: %v", err)
	}
	if evidence.PeakValue != "未标注" {
		t.Fatalf("unlabeled marker should be preserved, got %q", evidence.PeakValue)
	}
}

func TestParseEvidenceRejectsNonJSON(t *testing.T) {
	if _, err := ParseEvidence("抱歉，我无法处理图片。"); err == nil {
		t.Fatal("expected an error for a response without JSON")
	}
}

func TestParseEvidenceRejectsEmptyObject(t *testing.T) {
	if _, err := ParseEvidence("{}"); err == nil {
		t.Fatal("expected an error for an empty evidence object")
	}
}

func TestParseEvidenceCapsOversizedCollections(t *testing.T) {
	rows := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		rows = append(rows, `{"instance":"api-`+strings.Repeat("x", 3)+`"}`)
	}
	raw := `{"metric":"cpu","table":[` + strings.Join(rows, ",") + `]}`
	evidence, err := ParseEvidence(raw)
	if err != nil {
		t.Fatalf("ParseEvidence returned error: %v", err)
	}
	if len(evidence.Table) > 50 {
		t.Fatalf("table rows should be capped at 50, got %d", len(evidence.Table))
	}
}

func TestSniffMimeTypeUsesMagicBytes(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if got := SniffMimeType(png); got != "image/png" {
		t.Fatalf("expected image/png, got %q", got)
	}
	if got := SniffMimeType([]byte("not an image")); got != "" {
		t.Fatalf("expected empty mime for non-image, got %q", got)
	}
}

func TestFetchImageRejectsHostOutsideAllowlist(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("server must not be called for a non-allowlisted host")
	}))
	defer server.Close()

	_, _, err := FetchImage(context.Background(), server.URL+"/render", []string{"grafana.internal"}, 1<<20, time.Second)
	if err == nil || !strings.Contains(err.Error(), "VISION_ALLOWED_HOSTS") {
		t.Fatalf("expected allowlist rejection, got %v", err)
	}
}

func TestFetchImageRejectsNonHTTP(t *testing.T) {
	_, _, err := FetchImage(context.Background(), "file:///etc/passwd", []string{"localhost"}, 1<<20, time.Second)
	if err == nil {
		t.Fatal("expected scheme rejection")
	}
}

func TestFetchImageReturnsBytesForAllowedHost(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
	}))
	defer server.Close()

	// httptest 使用 127.0.0.1，故意把它放进白名单以验证正常路径。
	data, mimeType, err := FetchImage(context.Background(), server.URL+"/render", []string{"127.0.0.1"}, 1<<20, 5*time.Second)
	if err != nil {
		t.Fatalf("FetchImage returned error: %v", err)
	}
	if string(data) != string(png) {
		t.Fatal("unexpected image bytes")
	}
	if mimeType != "image/png" {
		t.Fatalf("unexpected mime: %q", mimeType)
	}
}

func TestRenderURLConvertsPanelAddress(t *testing.T) {
	raw := "https://grafana.example.com/d/C-nd6CrNk/ems?orgId=1&from=1795986593703&to=1796010845481"
	got, ok := RenderURL(raw, 1000, 500)
	if !ok {
		t.Fatal("panel address should be convertible to a render URL")
	}
	if !strings.HasPrefix(got, "https://grafana.example.com/render/d/C-nd6CrNk/ems?") {
		t.Fatalf("unexpected render url: %s", got)
	}
	for _, want := range []string{"width=1000", "height=500", "orgId=1", "from=1795986593703"} {
		if !strings.Contains(got, want) {
			t.Fatalf("render url missing %q: %s", want, got)
		}
	}
}

func TestRenderURLKeepsDSPanelPath(t *testing.T) {
	got, ok := RenderURL("https://grafana.example.com/d-solo/abc/api?panelId=12", 0, 0)
	if !ok {
		t.Fatal("d-solo panel address should be supported")
	}
	if !strings.Contains(got, "/render/d-solo/abc/api") {
		t.Fatalf("unexpected render url: %s", got)
	}
	if !strings.Contains(got, "width=1200") || !strings.Contains(got, "height=700") {
		t.Fatalf("default size should be applied: %s", got)
	}
}

func TestRenderURLAddsSizeToExistingRenderPath(t *testing.T) {
	got, ok := RenderURL("https://grafana.example.com/render/d/abc/api", 800, 400)
	if !ok || !strings.Contains(got, "/render/d/abc/api") || !strings.Contains(got, "width=800") {
		t.Fatalf("unexpected render url: %s ok=%v", got, ok)
	}
	// 不应重复添加 /render 前缀。
	if strings.Contains(got, "/render/render/") {
		t.Fatalf("render prefix duplicated: %s", got)
	}
}

func TestRenderURLRejectsNonPanelAddress(t *testing.T) {
	for _, raw := range []string{
		"https://grafana.example.com/api/health",
		"https://grafana.example.com/",
		"not-a-url",
	} {
		if _, ok := RenderURL(raw, 1200, 700); ok {
			t.Fatalf("%q should not be treated as a panel address", raw)
		}
	}
}

func TestFetchImageRejectsHTMLResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = w.Write([]byte("<html></html>"))
	}))
	defer server.Close()

	_, _, err := FetchImage(context.Background(), server.URL+"/d/abc/ems", []string{"127.0.0.1"}, 1<<20, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "render") {
		t.Fatalf("expected a content-type rejection mentioning the render endpoint, got %v", err)
	}
}
