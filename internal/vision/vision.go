// Package vision 调用多模态模型把监控截图转成结构化「观测证据」。
//
// 设计要点：对话模型只接收本包抽取后的结构化事实，不直接接收图片。
// 这样既绕开主对话模型不支持视觉的限制，也让数值可以被校验与回显。
package vision

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

// ErrNotConfigured 表示未配置视觉模型。
var ErrNotConfigured = errors.New("vision: analyzer is not configured (set VISION_BASE_URL or LLM_BASE_URL)")

// ErrUnsupportedImage 表示图片格式不受支持。
var ErrUnsupportedImage = errors.New("vision: unsupported image type")

// ErrImageTooLarge 表示图片超过体积上限。
var ErrImageTooLarge = errors.New("vision: image exceeds the size limit")

// 允许送入视觉模型的图片类型。
var allowedMimeTypes = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpeg",
	"image/webp": "webp",
	"image/gif":  "gif",
}

// maxFieldRunes 限制单个字段长度，避免异常输出撑大 prompt。
const maxFieldRunes = 400

// Series 是折线 / 柱状图上的一条序列摘要。
type Series struct {
	Name   string   `json:"name"`
	Points []string `json:"points"`
}

type CurveSample struct {
	TimeMS int64
	Value  float64
}

// Curve contains the timestamped samples returned by a Grafana query.
type Curve struct {
	Name, Unit string
	Samples    []CurveSample
}

// Evidence 是从截图中抽取出的结构化观测事实。
//
// 约定：值为 "未标注" 表示图上确实没有该信息，模型不得猜数。
type Evidence struct {
	Title         string              `json:"title"`
	ChartType     string              `json:"chart_type"`
	Metric        string              `json:"metric"`
	Units         string              `json:"units"`
	TimeRange     string              `json:"time_range"`
	AnomalyWindow string              `json:"anomaly_window"`
	PeakValue     string              `json:"peak_value"`
	Threshold     string              `json:"threshold"`
	Series        []Series            `json:"series"`
	CurveFacts    []string            `json:"curve_facts,omitempty"`
	Curves        []Curve             `json:"-"`
	Table         []map[string]string `json:"table"`
	Facts         []string            `json:"facts"`
	PromQL        string              `json:"promql"`
	Notes         string              `json:"notes"`
	SourceURL     string              `json:"source_url,omitempty"`
}

// Empty 表示没有抽取到任何可用事实。
func (e *Evidence) Empty() bool {
	if e == nil {
		return true
	}
	return strings.TrimSpace(e.Title) == "" &&
		strings.TrimSpace(e.Metric) == "" &&
		strings.TrimSpace(e.PeakValue) == "" &&
		len(e.Facts) == 0 &&
		len(e.Series) == 0 &&
		len(e.CurveFacts) == 0 &&
		len(e.Table) == 0 &&
		strings.TrimSpace(e.Notes) == ""
}

// AnalyzeRequest 是一次截图解析请求。
type AnalyzeRequest struct {
	// Image 是图片原始字节。
	Image []byte
	// MimeType 是图片类型，必须属于 PNG/JPEG/WebP/GIF。
	MimeType string
	// Question 是用户问题，用于让模型聚焦抽取相关字段。
	Question string
	// SourceURL 是图片来源链接（截图附件为空）。
	SourceURL string
}

// Analyzer 把截图转成结构化证据。
type Analyzer interface {
	Model() string
	Configured() bool
	Analyze(ctx context.Context, req AnalyzeRequest) (*Evidence, error)
}

// OpenAIAnalyzer 调用 OpenAI 兼容的多模态 /chat/completions。
type OpenAIAnalyzer struct {
	baseURL string
	apiKey  string
	model   string
	maxSize int64
	client  *http.Client
}

// NewOpenAI 创建视觉解析器。maxSizeBytes <= 0 时默认 8 MiB。
func NewOpenAI(cfg config.VisionConfig, client *http.Client) *OpenAIAnalyzer {
	if client == nil {
		timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = 60 * time.Second
		}
		client = &http.Client{Timeout: timeout}
	}
	maxSize := cfg.MaxImageBytes
	if maxSize <= 0 {
		maxSize = 8 << 20
	}
	return &OpenAIAnalyzer{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		maxSize: maxSize,
		client:  client,
	}
}

func (a *OpenAIAnalyzer) Model() string    { return a.model }
func (a *OpenAIAnalyzer) Configured() bool { return a != nil && a.baseURL != "" && a.model != "" }

const systemPrompt = `你是监控图表解析器，负责把 Grafana / Prometheus 截图转成结构化事实，供后续故障分析使用。

铁律：
1. 只输出一个 JSON 对象，不要输出 markdown 代码块、解释或多余文字。
2. 只记录图上真实可见的信息。图上没有的数值一律写 "未标注"，禁止推算、补全或编造。
3. 数值要连同单位原样记录（例如 "1420ms"、"91.2%"）。
4. promql 只有在图上明确出现了查询语句时才填写；否则输出空字符串。
5. facts 用中文短句，每条只陈述一个客观事实（指标名、阈值、异常区间、峰值、受影响实例等）。

JSON 结构：
{
  "title": "图表/面板标题",
  "chart_type": "line|bar|table|gauge|heatmap|stat|unknown",
  "metric": "主要指标名",
  "units": "单位",
  "time_range": "图上的时间范围",
  "anomaly_window": "异常时间段（图上无异常填 未标注）",
  "peak_value": "峰值",
  "threshold": "阈值/SLO 线",
  "series": [{"name": "序列名", "points": ["时间=值"]}],
  "table": [{"列名": "值"}],
  "facts": ["客观事实"],
  "promql": "",
  "notes": "解析不确定之处"
}`

type imageURL struct {
	URL string `json:"url"`
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type visionMessage struct {
	Role    string        `json:"role"`
	Content []contentPart `json:"content"`
}

type visionRequest struct {
	Model       string          `json:"model"`
	Messages    []visionMessage `json:"messages"`
	Temperature float64         `json:"temperature"`
	MaxTokens   int             `json:"max_tokens"`
}

type visionResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Analyze 调用视觉模型并解析出证据。
func (a *OpenAIAnalyzer) Analyze(ctx context.Context, req AnalyzeRequest) (*Evidence, error) {
	if !a.Configured() {
		return nil, ErrNotConfigured
	}
	mimeType := normalizeMime(req.MimeType)
	if _, ok := allowedMimeTypes[mimeType]; !ok {
		return nil, ErrUnsupportedImage
	}
	if int64(len(req.Image)) > a.maxSize {
		return nil, ErrImageTooLarge
	}
	if len(req.Image) == 0 {
		return nil, fmt.Errorf("%w: empty image", ErrUnsupportedImage)
	}

	prompt := "请解析这张监控截图。"
	if q := strings.TrimSpace(req.Question); q != "" {
		prompt += "\n用户问题是：" + truncate(q, maxFieldRunes) + "\n优先抽取与该问题相关的指标与异常信息。"
	}

	body := visionRequest{
		Model: a.model,
		Messages: []visionMessage{
			{Role: "system", Content: []contentPart{{Type: "text", Text: systemPrompt}}},
			{Role: "user", Content: []contentPart{
				{Type: "text", Text: prompt},
				{Type: "image_url", ImageURL: &imageURL{
					URL: "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(req.Image),
				}},
			}},
		},
		Temperature: 0,
		MaxTokens:   1200,
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("vision: encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("vision: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if a.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+a.apiKey)
	}

	resp, err := a.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("vision: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, fmt.Errorf("vision: upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var parsed visionResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("vision: decode response: %w", err)
	}
	if parsed.Error != nil {
		return nil, fmt.Errorf("vision: upstream error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("vision: empty choices in response")
	}

	evidence, err := ParseEvidence(parsed.Choices[0].Message.Content)
	if err != nil {
		return nil, err
	}
	evidence.SourceURL = req.SourceURL
	return evidence, nil
}

// ParseEvidence 从模型输出里抠出 JSON 并做结构校验。
// 兼容模型输出 ```json 代码块、前后夹带解释文字的情况。
func ParseEvidence(raw string) (*Evidence, error) {
	text := strings.TrimSpace(raw)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")

	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("vision: response contains no JSON object")
	}

	var evidence Evidence
	if err := json.Unmarshal([]byte(text[start:end+1]), &evidence); err != nil {
		return nil, fmt.Errorf("vision: invalid JSON: %w", err)
	}
	sanitize(&evidence)
	if evidence.Empty() {
		return nil, fmt.Errorf("vision: no usable evidence extracted")
	}
	return &evidence, nil
}

// sanitize 截断过长字段并限制集合大小，避免异常输出污染 prompt 与数据库。
func sanitize(e *Evidence) {
	e.Title = truncate(e.Title, maxFieldRunes)
	e.ChartType = truncate(e.ChartType, 40)
	e.Metric = truncate(e.Metric, maxFieldRunes)
	e.Units = truncate(e.Units, 40)
	e.TimeRange = truncate(e.TimeRange, maxFieldRunes)
	e.AnomalyWindow = truncate(e.AnomalyWindow, maxFieldRunes)
	e.PeakValue = truncate(e.PeakValue, 80)
	e.Threshold = truncate(e.Threshold, 80)
	e.PromQL = truncate(e.PromQL, maxFieldRunes)
	e.Notes = truncate(e.Notes, maxFieldRunes)

	if len(e.Series) > 10 {
		e.Series = e.Series[:10]
	}
	for i := range e.Series {
		e.Series[i].Name = truncate(e.Series[i].Name, 120)
		if len(e.Series[i].Points) > 40 {
			e.Series[i].Points = e.Series[i].Points[:40]
		}
		for j := range e.Series[i].Points {
			e.Series[i].Points[j] = truncate(e.Series[i].Points[j], 80)
		}
	}

	if len(e.Table) > 50 {
		e.Table = e.Table[:50]
	}
	for _, row := range e.Table {
		for k, v := range row {
			row[k] = truncate(v, 80)
		}
	}

	if len(e.Facts) > 20 {
		e.Facts = e.Facts[:20]
	}
	for i := range e.Facts {
		e.Facts[i] = truncate(e.Facts[i], maxFieldRunes)
	}
}

// FetchImage 下载链接指向的图片，用于「粘贴 Grafana 面板链接」的场景。
//
// 安全约束：仅允许 http/https；主机必须在 allowlist 内；禁止跳转到非白名单主机；
// 限制体积与超时。未开启或校验失败时返回错误，调用方按「仅文本引用」降级。
func FetchImage(ctx context.Context, rawURL string, allowedHosts []string, maxBytes int64, timeout time.Duration) ([]byte, string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, "", fmt.Errorf("vision: invalid url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, "", fmt.Errorf("vision: unsupported url scheme %q", parsed.Scheme)
	}
	if parsed.User != nil {
		return nil, "", fmt.Errorf("vision: url must not contain credentials")
	}
	host := strings.ToLower(parsed.Hostname())
	if !hostAllowed(host, allowedHosts) {
		return nil, "", fmt.Errorf("vision: host %q is not in VISION_ALLOWED_HOSTS", host)
	}
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("vision: too many redirects")
			}
			if !hostAllowed(strings.ToLower(req.URL.Hostname()), allowedHosts) {
				return fmt.Errorf("vision: redirect to host %q is not allowed", req.URL.Hostname())
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("vision: fetch image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("vision: fetch image status %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("vision: read image: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", ErrImageTooLarge
	}

	mimeType := normalizeMime(resp.Header.Get("Content-Type"))
	if _, ok := allowedMimeTypes[mimeType]; !ok {
		// 只有缺失或通用二进制类型时才按 PNG 兜底；
		// text/html 之类说明拿到的是面板页面而不是图片，必须明确拒绝。
		if mimeType != "" && mimeType != "application/octet-stream" {
			return nil, "", fmt.Errorf(
				"vision: link returned %q instead of an image; use the Grafana render endpoint (/render/d/<uid>/<slug>)",
				mimeType,
			)
		}
		mimeType = "image/png"
	}
	return data, mimeType, nil
}

// renderPathPattern 匹配 Grafana 的面板地址：/d/<uid>[/<slug>] 与 /d-solo/<uid>[/<slug>]。
var renderPathPattern = regexp.MustCompile(`^/d(-solo)?/([A-Za-z0-9_-]+)(?:/[^/]*)?$`)

// RenderURL 把 Grafana 面板浏览地址转换成可直接出图的 render 地址。
//
// 面板地址 /d/<uid>/<slug>?var-...&from=..&to=.. 返回的是 HTML 单页应用，
// 喂给视觉模型没有意义；/render/d/<uid>/<slug>... 才能返回 PNG。
// 已经带有 /render/ 的地址只补尺寸参数；其它地址返回 false 由调用方降级为文本参考。
func RenderURL(rawURL string, width, height int) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" {
		return "", false
	}
	if width <= 0 {
		width = 1200
	}
	if height <= 0 {
		height = 700
	}

	path := parsed.Path
	target := ""
	switch {
	case strings.HasPrefix(path, "/render/"):
		target = path
	case renderPathPattern.MatchString(path):
		target = "/render" + path
	default:
		return "", false
	}

	parsed.Path = target
	query := parsed.Query()
	query.Set("width", strconv.Itoa(width))
	query.Set("height", strconv.Itoa(height))
	parsed.RawQuery = query.Encode()
	return parsed.String(), true
}

func hostAllowed(host string, allowed []string) bool {
	for _, item := range allowed {
		candidate := strings.ToLower(strings.TrimSpace(item))
		if candidate == "" {
			continue
		}
		if candidate == host || strings.HasSuffix(host, "."+candidate) {
			return true
		}
	}
	return false
}

func normalizeMime(raw string) string {
	if raw == "" {
		return ""
	}
	if parsed, _, err := mime.ParseMediaType(raw); err == nil {
		raw = parsed
	}
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "image/jpg" {
		raw = "image/jpeg"
	}
	return raw
}

// SniffMimeType 根据图片魔数推断类型，忽略客户端声明的 Content-Type。
func SniffMimeType(data []byte) string {
	detected := http.DetectContentType(data)
	if _, ok := allowedMimeTypes[detected]; ok {
		return detected
	}
	return ""
}

func truncate(s string, limit int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}
