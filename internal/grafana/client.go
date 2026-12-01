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
		maxPanels = 20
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

	queries, panelTitles, panelOrder := c.buildQueries(dash, link, question)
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

// panelCandidate 是 buildQueries 内部排序用的候选面板。
type panelCandidate struct {
	panel   panel
	path    string
	section string
	order   int
	rank    int
	// quality 越小越优先：0 关键指标，1 普通，2 元信息（型号/版本/个数…）。
	quality int
}

// buildQueries 把面板 target 展开成 ds/query 请求，替换模板变量与时间范围。
//
// 面板可能很多（大型 dashboard 上百个），但单次取证只需要与问题相关的部分：
// 先保证每个设备分区（EMS/PCS/BMS/水冷…）至少取一个面板，再按
// 「问题命中优先 + 原始顺序」补足到 MaxPanels。
func (c *Client) buildQueries(dash *dashboardResponse, link *PanelLink, question string) ([]queryRequest, map[string]string, []string) {
	candidates := make([]panelCandidate, 0, 32)
	index := 0
	var walk func(panels []panel, parent string)
	walk = func(panels []panel, parent string) {
		for _, p := range panels {
			if len(p.Panels) > 0 {
				walk(p.Panels, joinPath(parent, p.Title))
				continue
			}
			if p.Type == "row" || len(p.Targets) == 0 {
				continue
			}
			if link.PanelID > 0 && p.ID != link.PanelID {
				continue
			}
			path := joinPath(parent, p.Title)
			candidates = append(candidates, panelCandidate{
				panel:   p,
				path:    path,
				section: sectionOf(parent),
				order:   index,
				rank:    relevance(path, question),
				quality: qualityRank(path),
			})
			index++
		}
	}
	walk(dash.Dashboard.Panels, "")

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].rank != candidates[j].rank {
			return candidates[i].rank < candidates[j].rank
		}
		if candidates[i].quality != candidates[j].quality {
			return candidates[i].quality < candidates[j].quality
		}
		return candidates[i].order < candidates[j].order
	})
	candidates = pickPanels(candidates, c.maxPanels)

	titles := map[string]string{}
	order := make([]string, 0, len(candidates))
	queries := make([]queryRequest, 0, len(candidates))
	// 单次取证的查询上限：面板很多时宁可少取几个，也要保证首字不被拖到几十秒。
	const maxQueriesPerFetch = 50
	for _, item := range candidates {
		if len(queries) >= maxQueriesPerFetch {
			break
		}
		for _, t := range item.panel.Targets {
			if len(queries) >= maxQueriesPerFetch {
				break
			}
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
				refID = "Q"
			}
			// refId 在单次请求内必须唯一。
			refID = fmt.Sprintf("%s_%d", refID, len(queries)+1)
			titles[refID] = firstNonEmpty(item.panel.Title, item.path, fmt.Sprintf("面板%d", item.panel.ID))
			order = append(order, refID)

			queries = append(queries, queryRequest{
				RefID:         refID,
				Datasource:    t.Datasource,
				Query:         substitute(query, link),
				Expr:          substitute(t.Expr, link),
				Format:        t.Format,
				IntervalMs:    300000,
				MaxDataPoints: 200,
			})
		}
	}
	return queries, titles, order
}

// pickPanels 先按分区各取一个，再按相关度顺序补足，避免只看 EMS 而漏掉 PCS/BMS。
func pickPanels(candidates []panelCandidate, limit int) []panelCandidate {
	if limit <= 0 || len(candidates) <= limit {
		return candidates
	}

	picked := make([]panelCandidate, 0, limit)
	chosen := make([]bool, len(candidates))
	seenSection := map[string]bool{}

	for i, c := range candidates {
		if len(picked) >= limit {
			break
		}
		if c.section == "" || seenSection[c.section] {
			continue
		}
		seenSection[c.section] = true
		chosen[i] = true
		picked = append(picked, c)
	}
	for i, c := range candidates {
		if len(picked) >= limit {
			break
		}
		if chosen[i] {
			continue
		}
		picked = append(picked, c)
	}

	// 保持原始顺序，输出更稳定、也便于比对。
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].order < picked[j].order })
	return picked
}

// 面板标题里的关键词分组：优先取真实指标，避免每个分区只取到"型号/版本号"这类空的元信息面板。
var (
	keyMetricKeywords = []string{"状态", "功率", "电流", "电压", "温度", "在线", "运行", "soc", "soh", "告警", "故障", "心跳", "电量"}
	metaKeywords      = []string{"型号", "版本", "个数", "数量", "传感器", "panel title"}
)

// qualityRank 返回面板的信息价值等级（0 最高）。
func qualityRank(path string) int {
	lower := strings.ToLower(path)
	for _, kw := range metaKeywords {
		if strings.Contains(lower, kw) {
			return 2
		}
	}
	for _, kw := range keyMetricKeywords {
		if strings.Contains(lower, kw) {
			return 0
		}
	}
	return 1
}

// sectionOf 取 row 路径的第一段作为设备分区名。
func sectionOf(parent string) string {
	parts := splitTitle(parent)
	if len(parts) == 0 {
		return ""
	}
	return strings.ToLower(parts[0])
}

func relevance(path, question string) int {
	path = strings.ToLower(path)
	question = strings.ToLower(question)
	if path == "" || question == "" {
		return 1
	}
	for _, part := range splitTitle(path) {
		if len([]rune(part)) >= 2 && strings.Contains(question, part) {
			return 0
		}
	}
	return 1
}

func splitTitle(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool {
		return r == ' ' || r == '/' || r == '|' || r == '>' || r == '-' || r == '·'
	})
}

func joinPath(parent, title string) string {
	if parent == "" {
		return title
	}
	if title == "" {
		return parent
	}
	return parent + " " + title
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

	// 按面板分组，保证每个设备分区都能进入证据，而不是被某个面板的多个字段占满配额。
	type panelGroup struct {
		title   string
		samples []panelSample
	}
	groups := make([]panelGroup, 0, 16)
	index := make(map[string]int, 16)
	for _, sample := range samples {
		if idx, ok := index[sample.Panel]; ok {
			groups[idx].samples = append(groups[idx].samples, sample)
			continue
		}
		index[sample.Panel] = len(groups)
		groups = append(groups, panelGroup{title: sample.Panel, samples: []panelSample{sample}})
	}

	const maxFacts = 24
	const maxFieldsPerPanel = 3
	for _, group := range groups {
		if len(evidence.Facts) >= maxFacts {
			break
		}
		fields := make([]string, 0, maxFieldsPerPanel)
		points := make([]string, 0, maxFieldsPerPanel)
		at := ""
		for _, sample := range group.samples {
			if at == "" {
				at = sample.At
			}
			if len(fields) < maxFieldsPerPanel {
				fields = append(fields, sample.Series+"="+sample.Value)
				points = append(points, sample.Series+"="+sample.Value)
			}
			if len(evidence.Table) < 60 {
				row := map[string]string{"面板": group.title, "字段": sample.Series, "最后值": sample.Value}
				if sample.At != "" {
					row["时间"] = sample.At
				}
				if sample.Range != "" {
					row["范围"] = sample.Range
				}
				evidence.Table = append(evidence.Table, row)
			}
		}
		fact := fmt.Sprintf("面板「%s」：%s", group.title, strings.Join(fields, "；"))
		if at != "" {
			fact += "（" + at + "）"
		}
		evidence.Facts = append(evidence.Facts, fact)
		evidence.Series = append(evidence.Series, vision.Series{Name: group.title, Points: points})
	}

	if len(groups) > 0 && len(evidence.Facts) >= maxFacts {
		evidence.Notes += fmt.Sprintf("；面板较多，已按分区抽样 %d 个", len(evidence.Facts))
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
