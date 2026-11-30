package document

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

// ParsedDocument 对应 Parser 服务契约中的 document 字段。
type ParsedDocument struct {
	Filename  string   `json:"filename"`
	FileType  string   `json:"file_type"`
	PageCount int      `json:"page_count"`
	SizeBytes int64    `json:"size_bytes"`
	Parser    string   `json:"parser"`
	Warnings  []string `json:"warnings"`
}

// Block 是 Parser 返回的结构化内容块。
type Block struct {
	Type  string         `json:"type"`
	Level int            `json:"level"`
	Page  int            `json:"page"`
	Text  string         `json:"text"`
	Table *Table         `json:"table"`
	Meta  map[string]any `json:"meta"`
}

// Table 是表格块的行列内容。
type Table struct {
	Rows [][]string `json:"rows"`
}

// ParseResult 是 Parser 服务的完整响应。
type ParseResult struct {
	Document ParsedDocument `json:"document"`
	Blocks   []Block        `json:"blocks"`
}

// Parser 解析文档为结构化块。
type Parser interface {
	Parse(ctx context.Context, filename string, r io.Reader) (*ParseResult, error)
	Configured() bool
}

// HTTPParser 调用独立的 parser 服务（POST /parse，multipart 字段名 file）。
type HTTPParser struct {
	baseURL string
	client  *http.Client
}

// NewHTTPParser 创建 Parser HTTP 客户端。
func NewHTTPParser(cfg config.ParserConfig) *HTTPParser {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if cfg.TimeoutSeconds <= 0 {
		timeout = 120 * time.Second
	}
	return &HTTPParser{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		client:  &http.Client{Timeout: timeout},
	}
}

func (p *HTTPParser) Configured() bool { return p != nil && p.baseURL != "" }

// parseURL 按契约拼接 /api/v1/parse；若 baseURL 已包含 /api/v1 则不重复追加。
func (p *HTTPParser) parseURL() string {
	base := p.baseURL
	if !strings.HasSuffix(base, "/api/v1") {
		base += "/api/v1"
	}
	return base + "/parse"
}

// Parse 以流式 multipart 上传文件并解析响应。
func (p *HTTPParser) Parse(ctx context.Context, filename string, r io.Reader) (*ParseResult, error) {
	if !p.Configured() {
		return nil, fmt.Errorf("document: parser is not configured (set PARSER_BASE_URL)")
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)

	go func() {
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, r); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if err := mw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.parseURL(), pr)
	if err != nil {
		_ = pr.Close()
		return nil, fmt.Errorf("document: build parser request: %w", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("document: call parser: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("document: parser status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var result ParseResult
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("document: decode parser response: %w", err)
	}
	return &result, nil
}
