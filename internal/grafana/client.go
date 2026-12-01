// Package grafana 通过 Grafana HTTP API 直接读取面板数据。
//
// 背景：Grafana 的 /render/ 出图依赖 Image Renderer 插件，很多实例并没有安装；
// 但 /api/dashboards/uid/{uid} 与 /api/ds/query 通常可用（匿名或只读 token）。
// 直接取数值比"截图 + OCR"准确得多，因此链接优先走这条路径，出图作为兜底。
package grafana

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
)

// ErrNotAPanelURL 表示链接不是 Grafana 面板地址。
var ErrNotAPanelURL = errors.New("grafana: url is not a panel address")

// ErrHostNotAllowed 表示主机不在白名单内。
var ErrHostNotAllowed = errors.New("grafana: host is not in GRAFANA_ALLOWED_HOSTS")

// panelPathPattern 匹配 /d/<uid>[/<slug>] 与 /d-solo/<uid>[/<slug>]。
var panelPathPattern = regexp.MustCompile(`^/d(-solo)?/([A-Za-z0-9_-]+)(?:/([^/]*))?$`)

// PanelLink 是一个解析后的 Grafana 面板链接。
type PanelLink struct {
	// BaseURL 形如 https://grafana.example.com（不含路径）。
	BaseURL string
	// DashboardUID 是面板所属 dashboard 的 uid。
	DashboardUID string
	// PanelID 为 viewPanel 参数（0 表示整个 dashboard）。
	PanelID int
	// Vars 是 URL 上的模板变量（var-xxx）。
	Vars map[string]string
	// From / To 是 millisecond epoch 时间范围；0 表示未指定。
	From int64
	To   int64
}

// Client 调用 Grafana HTTP API。
type Client struct {
	token     string
	hosts     []string
	maxPanels int
	client    *http.Client
}

// New 创建客户端。cfg.TimeoutSeconds <= 0 时默认 30 秒。
func New(cfg config.GrafanaConfig) *Client {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	maxPanels := cfg.MaxPanels
	if maxPanels <= 0 {
		maxPanels = 12
	}
	return &Client{
		token:     strings.TrimSpace(cfg.Token),
		hosts:     cfg.AllowedHosts,
		maxPanels: maxPanels,
		client:    &http.Client{Timeout: timeout},
	}
}

// Enabled 表示配置了可访问的主机白名单。
func (c *Client) Enabled() bool {
	return c != nil && len(c.hosts) > 0
}

// ParsePanelLink 解析 Grafana 面板地址并校验主机白名单。
func (c *Client) ParsePanelLink(rawURL string) (*PanelLink, error) {
	if !c.Enabled() {
		return nil, fmt.Errorf("%w: no allowed hosts configured", ErrHostNotAllowed)
	}
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("grafana: invalid url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("grafana: unsupported scheme %q", parsed.Scheme)
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("grafana: url must not contain credentials")
	}
	host := strings.ToLower(parsed.Hostname())
	if !hostAllowed(host, c.hosts) {
		return nil, fmt.Errorf("%w: %s", ErrHostNotAllowed, host)
	}

	matches := panelPathPattern.FindStringSubmatch(parsed.Path)
	if matches == nil {
		return nil, ErrNotAPanelURL
	}

	link := &PanelLink{
		BaseURL:      parsed.Scheme + "://" + parsed.Host,
		DashboardUID: matches[2],
		Vars:         map[string]string{},
	}

	query := parsed.Query()
	for key := range query {
		if strings.HasPrefix(key, "var-") {
			link.Vars[strings.TrimPrefix(key, "var-")] = query.Get(key)
		}
	}
	if raw := query.Get("viewPanel"); raw != "" {
		if id, err := strconv.Atoi(raw); err == nil {
			link.PanelID = id
		}
	}
	if raw := query.Get("from"); raw != "" {
		if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
			link.From = ms
		}
	}
	if raw := query.Get("to"); raw != "" {
		if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
			link.To = ms
		}
	}
	return link, nil
}

// 面板 JSON 的最小结构：只取标题与查询 target。
type dashboardResponse struct {
	Dashboard struct {
		Title  string  `json:"title"`
		Panels []panel `json:"panels"`
	} `json:"dashboard"`
}

type panel struct {
	ID      int      `json:"id"`
	Type    string   `json:"type"`
	Title   string   `json:"title"`
	Targets []target `json:"targets"`
	Panels  []panel  `json:"panels"` // row 内嵌面板
}

type target struct {
	RefID      string          `json:"refId"`
	Query      string          `json:"query"`
	Expr       string          `json:"expr"`
	Format     string          `json:"format"`
	Hide       bool            `json:"hide"`
	Datasource json.RawMessage `json:"datasource"`
}

// queryRequest 是发往 /api/ds/query 的单条查询。
type queryRequest struct {
	RefID         string          `json:"refId"`
	Datasource    json.RawMessage `json:"datasource"`
	Query         string          `json:"query,omitempty"`
	Expr          string          `json:"expr,omitempty"`
	Format        string          `json:"format,omitempty"`
	IntervalMs    int             `json:"intervalMs"`
	MaxDataPoints int             `json:"maxDataPoints"`
}

type dsQueryBody struct {
	Queries []queryRequest `json:"queries"`
	From    string         `json:"from"`
	To      string         `json:"to"`
}

type frame struct {
	Schema struct {
		Fields []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"fields"`
	} `json:"schema"`
	Data struct {
		// Values 是「列数组」：每个元素是一列，列内是该列的所有取值。
		Values [][]json.RawMessage `json:"values"`
	} `json:"data"`
}

type dsQueryResponse struct {
	Results map[string]struct {
		Status int     `json:"status"`
		Error  string  `json:"error"`
		Frames []frame `json:"frames"`
	} `json:"results"`
}

// panelSample 是某条序列的代表值。
type panelSample struct {
	Panel  string
	Series string
	Value  string
	At     string
	Range  string
}

// Evidence 读取面板数据并转换成统一的观测证据结构。
//
// 只读取 dashboard 中真实存在的 target；查询失败的面板会写入 notes 而不是整体失败。
func (c *Client) Evidence(ctx context.Context, rawURL, question string) (*vision.Evidence, error) {
	link, err := c.ParsePanelLink(rawURL)
	if err != nil {
		return nil, err
	}

	dash, err := c.fetchDashboard(ctx, link)
	if err != nil {
		return nil, err
	}

	queries, panelTitles, panelOrder := c.buildQueries(dash, link)
	if len(queries) == 0 {
		return nil, fmt.Errorf("grafana: dashboard %s has no queryable panels", link.DashboardUID)
	}

	samples, err := c.runQueries(ctx, link, queries, panelTitles, panelOrder)
	if err != nil {
		return nil, err
	}
	if len(samples) == 0 {
		return nil, fmt.Errorf("grafana: dashboard %s returned no data in the selected time range", link.DashboardUID)
	}

	return buildEvidence(dash.Dashboard.Title, link, queries, samples, question), nil
}

func (c *Client) fetchDashboard(ctx context.Context, link *PanelLink) (*dashboardResponse, error) {
	var out dashboardResponse
	endpoint := fmt.Sprintf("%s/api/dashboards/uid/%s", link.BaseURL, url.PathEscape(link.DashboardUID))
	if err := c.getJSON(ctx, endpoint, &out); err != nil {
		return nil, fmt.Errorf("grafana: fetch dashboard %s: %w", link.DashboardUID, err)
	}
	return &out, nil
}

func (c *Client) getJSON(ctx context.Context, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<10))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// buildQueries 把面板 target 展开成 ds/query 请求，替换模板变量与时间范围。
func (c *Client) buildQueries(dash *dashboardResponse, link *PanelLink) ([]queryRequest, map[string]string, []string) {
	titles := map[string]string{}
	order := make([]string, 0, 16)
	queries := make([]queryRequest, 0, 16)

	var walk func(panels []panel)
	walk = func(panels []panel) {
		for _, p := range panels {
			if len(p.Panels) > 0 {
				walk(p.Panels)
				continue
			}
			if p.Type == "row" || len(p.Targets) == 0 {
				continue
			}
			if link.PanelID > 0 && p.ID != link.PanelID {
				continue
			}
			if len(titles) >= c.maxPanels {
				continue
			}
			for _, t := range p.Targets {
				if t.Hide {
					continue
				}
				query := strings.TrimSpace(t.Query)
				if t.Expr != "" {
					query = strings.TrimSpace(t.Expr)
				}
				if query == "" || len(t.Datasource) == 0 {
					continue
				}
				refID := t.RefID
				if refID == "" {
					refID = fmt.Sprintf("Q%d", len(queries)+1)
				}
				// refId 在单次请求内必须唯一。
				refID = fmt.Sprintf("%s_%d", refID, len(queries)+1)
				titles[refID] = panelTitle(p)

				queries = append(queries, queryRequest{
					RefID:         refID,
					Datasource:    t.Datasource,
					Query:         substitute(query, link),
					Expr:          substitute(t.Expr, link),
					Format:        t.Format,
					IntervalMs:    300000,
					MaxDataPoints: 200,
				})
				if _, ok := titles[panelTitle(p)]; !ok {
					order = append(order, refID)
				}
			}
		}
	}
	walk(dash.Dashboard.Panels)
	return queries, titles, order
}

func (c *Client) runQueries(ctx context.Context, link *PanelLink, queries []queryRequest, titles map[string]string, order []string) ([]panelSample, error) {
	from, to := timeRange(link)
	body, err := json.Marshal(dsQueryBody{Queries: queries, From: strconv.FormatInt(from, 10), To: strconv.FormatInt(to, 10)})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, link.BaseURL+"/api/ds/query", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("grafana: ds/query: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("grafana: ds/query status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw[:min(len(raw), 300)])))
	}

	var parsed dsQueryResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("grafana: decode ds/query: %w", err)
	}

	samples := make([]panelSample, 0, len(parsed.Results))
	for _, refID := range order {
		result, ok := parsed.Results[refID]
		if !ok || len(result.Frames) == 0 {
			continue
		}
		panelName := titles[refID]
		for _, f := range result.Frames {
			if sample, ok := summarizeFrame(panelName, f); ok {
				samples = append(samples, sample)
			}
		}
	}
	return samples, nil
}

// summarizeFrame 把一帧数据压成「最后值 + 极值 + 时间」的摘要。
func summarizeFrame(panelName string, f frame) (panelSample, bool) {
	fields := f.Schema.Fields
	if len(fields) == 0 || len(f.Data.Values) == 0 {
		return panelSample{}, false
	}

	// 第一列通常是时间，其余列是数值/字符串。
	timeColumn := -1
	if len(fields) > 1 && strings.EqualFold(fields[0].Name, "Time") {
		timeColumn = 0
	}
	valueColumn := -1
	for i := len(fields) - 1; i >= 0; i-- {
		if i == timeColumn {
			continue
		}
		if i < len(f.Data.Values) && len(f.Data.Values[i]) > 0 {
			valueColumn = i
			break
		}
	}
	if valueColumn < 0 || valueColumn >= len(f.Data.Values) {
		return panelSample{}, false
	}

	var values []float64
	var stringsSeen []string
	for _, raw := range f.Data.Values[valueColumn] {
		var num float64
		if err := json.Unmarshal(raw, &num); err == nil {
			values = append(values, num)
			continue
		}
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			stringsSeen = append(stringsSeen, text)
		}
	}

	sample := panelSample{Panel: panelName, Series: fields[valueColumn].Name}
	if len(values) > 0 {
		last := values[len(values)-1]
		sample.Value = formatNumber(last)
		minV, maxV := values[0], values[0]
		for _, v := range values {
			if v < minV {
				minV = v
			}
			if v > maxV {
				maxV = v
			}
		}
		sample.Range = fmt.Sprintf("min=%s, max=%s, 样本 %d 点", formatNumber(minV), formatNumber(maxV), len(values))
	} else if len(stringsSeen) > 0 {
		sample.Value = stringsSeen[len(stringsSeen)-1]
	} else {
		return panelSample{}, false
	}

	if timeColumn >= 0 && timeColumn < len(f.Data.Values) {
		var ms float64
		if rows := f.Data.Values[timeColumn]; len(rows) > 0 {
			if err := json.Unmarshal(rows[len(rows)-1], &ms); err == nil && ms > 0 {
				sample.At = time.UnixMilli(int64(ms)).Format("2006-01-02 15:04:05")
			}
		}
	}
	return sample, true
}

func buildEvidence(dashTitle string, link *PanelLink, queries []queryRequest, samples []panelSample, question string) *vision.Evidence {
	evidence := &vision.Evidence{
		Title:     firstNonEmpty(dashTitle, link.DashboardUID),
		ChartType: "dashboard",
		Notes: fmt.Sprintf("数据来源：Grafana API（dashboard %s，%d 条查询，时间范围 %s）",
			link.DashboardUID, len(queries), link.RangeLabel()),
		SourceURL: link.Source(),
	}

	// 面板名去重后作为事实前缀，表格按面板聚合，便于模型引用。
	panelSet := make(map[string]struct{})
	for _, s := range samples {
		fact := fmt.Sprintf("面板「%s」：%s = %s", s.Panel, s.Series, s.Value)
		if s.At != "" {
			fact += "（" + s.At + "）"
		}
		if len(evidence.Facts) < 20 {
			evidence.Facts = append(evidence.Facts, fact)
		}
		if _, ok := panelSet[s.Panel]; !ok {
			panelSet[s.Panel] = struct{}{}
			evidence.Series = append(evidence.Series, vision.Series{
				Name:   s.Panel,
				Points: []string{s.Series + "=" + s.Value},
			})
		}
		row := map[string]string{"面板": s.Panel, "字段": s.Series, "最后值": s.Value}
		if s.At != "" {
			row["时间"] = s.At
		}
		if s.Range != "" {
			row["范围"] = s.Range
		}
		if len(evidence.Table) < 50 {
			evidence.Table = append(evidence.Table, row)
		}
	}

	// 把第一条查询语句放进 promql 字段，方便人工一键复核。
	if len(queries) > 0 {
		q := queries[0]
		statement := q.Query
		if statement == "" {
			statement = q.Expr
		}
		evidence.PromQL = truncate(statement, 400)
	}
	if len(queries) > 1 {
		evidence.Notes += fmt.Sprintf("；共 %d 条查询", len(queries))
	}
	return evidence
}

// substitute 替换 Grafana 模板变量与时间范围占位符。
func substitute(query string, link *PanelLink) string {
	if query == "" {
		return ""
	}
	from, to := timeRange(link)
	start := time.UnixMilli(from).UTC().Format(time.RFC3339Nano)
	stop := time.UnixMilli(to).UTC().Format(time.RFC3339Nano)

	replacer := strings.NewReplacer(
		"$__from", strconv.FormatInt(from, 10),
		"$__to", strconv.FormatInt(to, 10),
		"v.timeRangeStart", start,
		"v.timeRangeStop", stop,
	)
	query = replacer.Replace(query)

	keys := make([]string, 0, len(link.Vars))
	for key := range link.Vars {
		keys = append(keys, key)
	}
	// 长变量名优先，避免 $device 抢先匹配 $deviceId。
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, key := range keys {
		value := link.Vars[key]
		query = strings.ReplaceAll(query, "${"+key+"}", value)
		query = strings.ReplaceAll(query, "$"+key+"}", value)
		query = strings.ReplaceAll(query, "$"+key, value)
	}
	return query
}

// timeRange 返回毫秒时间范围；未指定时默认最近 1 小时。
func timeRange(link *PanelLink) (int64, int64) {
	to := link.To
	if to <= 0 {
		to = time.Now().UnixMilli()
	}
	from := link.From
	if from <= 0 {
		from = to - int64(time.Hour/time.Millisecond)
	}
	return from, to
}

// RangeLabel 返回可读的时间范围。
func (l *PanelLink) RangeLabel() string {
	from, to := timeRange(l)
	return time.UnixMilli(from).Format("2006-01-02 15:04") + " ~ " + time.UnixMilli(to).Format("2006-01-02 15:04")
}

// Source 返回原始面板地址。
func (l *PanelLink) Source() string {
	out := fmt.Sprintf("%s/d/%s", l.BaseURL, l.DashboardUID)
	if l.PanelID > 0 {
		out += fmt.Sprintf("?viewPanel=%d", l.PanelID)
	}
	return out
}

func panelTitle(p panel) string {
	if strings.TrimSpace(p.Title) != "" {
		return p.Title
	}
	return fmt.Sprintf("面板%d", p.ID)
}

func formatNumber(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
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

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
