package grafana

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
	"github.com/google/uuid"
)

type PanelQueryStatus struct {
	Ref    string `json:"ref"`
	Status string `json:"status"`
}

func varsMatch(fixed, candidate map[string][]string) bool {
	for name, values := range fixed {
		if !slices.Equal(values, candidate[name]) {
			return false
		}
	}
	return true
}

// CompactTargetURL persists only the dashboard, panel, organization and chosen
// fixed variables. The input may be either a full URL or an existing template.
func (c *MCPClient) CompactTargetURL(target MCPTarget, fixed []string) (string, error) {
	if err := c.ValidateManagedTarget(target); err != nil {
		return "", err
	}
	link, _ := c.panels.ParsePanelLink(target.URL)
	return c.compactDashboardLink(target.KnowledgeID, link, fixed)
}

// CompactDashboardURL saves the dashboard context without binding it to one panel.
func (c *MCPClient) CompactDashboardURL(kbID uuid.UUID, raw string) (string, error) {
	link, err := c.ValidateDashboardLink(kbID, raw)
	if err != nil {
		return "", err
	}
	link.PanelID = 0
	return c.compactDashboardLink(kbID, link, nil)
}

func (c *MCPClient) compactDashboardLink(kbID uuid.UUID, link *PanelLink, fixed []string) (string, error) {
	built, err := url.Parse(link.Source())
	if err != nil {
		return "", err
	}
	values := built.Query()
	if link.OrgID != "" {
		values.Set("orgId", link.OrgID)
	}
	if bucket := link.Var("bucket"); bucket != "" {
		values.Set("var-bucket", bucket)
	} else {
		for _, scope := range c.scopes[kbID] {
			if scope.BaseURL == link.BaseURL && scope.OrgID == link.OrgID &&
				scope.DashboardUID == link.DashboardUID && varsMatch(link.Vars, scope.Vars) && scope.Var("bucket") != "" {
				return "", errors.New("此看板需要固定数据桶，请在面板链接中保留 var-bucket")
			}
		}
	}
	for _, name := range fixed {
		value, found := link.Vars[name]
		if !found || len(value) != 1 {
			return "", fmt.Errorf("固定变量 %q 必须在面板链接中出现一次", name)
		}
		values.Set("var-"+name, value[0])
	}
	built.RawQuery = values.Encode()
	return built.String(), nil
}

// MatchesContext returns true for links from the template's dashboard. When
// matching automatically, a source with a panel ID must name the same panel.
func (c *MCPClient) MatchesContext(target MCPTarget, raw string, samePanel bool) bool {
	return c.matchesContext(target, raw, samePanel, false)
}

// MatchesMiniDashboardContext allows cross-origin matches only within the configured group.
func (c *MCPClient) MatchesMiniDashboardContext(target MCPTarget, raw string) bool {
	return c.matchesContext(target, raw, false, true)
}

func (c *MCPClient) matchesContext(target MCPTarget, raw string, samePanel, miniDashboard bool) bool {
	if c == nil {
		return false
	}
	template, err := c.panels.ParsePanelLink(target.URL)
	if err != nil {
		return false
	}
	source, err := c.panels.ParsePanelLink(raw)
	if err != nil || template.DashboardUID != source.DashboardUID || !c.sameOrganization(template.OrgID, source.OrgID) ||
		(samePanel && source.PanelID > 0 && template.PanelID != source.PanelID) {
		return false
	}
	if !c.UsesAnonymousTransport() {
		return template.BaseURL == source.BaseURL
	}
	if !miniDashboard {
		return true
	}
	templateOrigin, sourceOrigin := normalizedOrigin(template.BaseURL), normalizedOrigin(source.BaseURL)
	return templateOrigin == sourceOrigin || (c.panels.sharedMiniOrigins[templateOrigin] && c.panels.sharedMiniOrigins[sourceOrigin])
}

// ParsePanelLink already validated the URL. Treat the default port and a
// trailing DNS dot as equivalent when comparing the saved and pasted origins.
func normalizedOrigin(origin string) string {
	u, _ := url.Parse(origin)
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}

func (c *MCPClient) ResolvePanelTarget(target MCPTarget, raw string) (MCPTarget, error) {
	return c.resolvePanelTarget(target, raw, false)
}

func (c *MCPClient) ResolveMiniDashboardTarget(target MCPTarget, raw string) (MCPTarget, bool, error) {
	if !c.MatchesMiniDashboardContext(target, raw) {
		return target, false, errors.New("粘贴的 Grafana 链接与 mini Dashboard 的来源、看板或组织不一致")
	}
	template, _ := c.panels.ParsePanelLink(target.URL)
	source, _ := c.panels.ParsePanelLink(raw)
	regional := normalizedOrigin(template.BaseURL) != normalizedOrigin(source.BaseURL)
	resolved, err := c.resolvePanelTarget(target, raw, regional)
	return resolved, regional, err
}

func (c *MCPClient) resolvePanelTarget(target MCPTarget, raw string, regional bool) (MCPTarget, error) {
	if raw == "" {
		if err := c.ValidateManagedPanel(target); err != nil {
			return target, errors.New("请粘贴包含设备变量的完整 Grafana 链接，再查询此面板")
		}
		return target, nil
	}
	if !c.MatchesContext(target, raw, false) {
		return target, errors.New("粘贴的 Grafana 链接与所选模板的看板或组织不一致")
	}
	template, _ := c.panels.ParsePanelLink(target.URL)
	source, _ := c.panels.ParsePanelLink(raw)
	for name, values := range template.Vars {
		if regional && name == "bucket" {
			continue
		}
		if supplied, exists := source.Vars[name]; exists && !slices.Equal(values, supplied) {
			return target, fmt.Errorf("链接里的固定变量 %q 与面板模板不一致", name)
		}
		source.Vars[name] = values
	}
	if c.UsesAnonymousTransport() {
		template.BaseURL = source.BaseURL
		template.Slug = source.Slug
		if source.OrgID != "" {
			template.OrgID = source.OrgID
		}
	}
	built, _ := url.Parse(template.Source())
	values := built.Query()
	if template.OrgID != "" {
		values.Set("orgId", template.OrgID)
	}
	for name, vars := range source.Vars {
		for _, value := range vars {
			values.Add("var-"+name, value)
		}
	}
	if source.FromRaw != "" {
		values.Set("from", source.FromRaw)
	}
	if source.ToRaw != "" {
		values.Set("to", source.ToRaw)
	}
	built.RawQuery = values.Encode()
	target.URL = built.String()
	if err := c.ValidateManagedPanel(target); err != nil {
		return target, err
	}
	return target, nil
}

// PanelEvidence discovers the target indexes before querying. Grafana MCP
// executes one query index per call, so we combine the results here.
func (c *MCPClient) PanelEvidence(ctx context.Context, target MCPTarget, window time.Duration) (*vision.Evidence, string, []PanelQueryStatus, error) {
	return c.PanelEvidenceAt(ctx, target, window, time.Now())
}

// PanelEvidenceAt anchors relative Grafana links to the same instant across a batch of panels.
func (c *MCPClient) PanelEvidenceAt(ctx context.Context, target MCPTarget, window time.Duration, now time.Time) (*vision.Evidence, string, []PanelQueryStatus, error) {
	if err := c.ValidateManagedPanel(target); err != nil {
		return nil, "", nil, err
	}
	link, _ := c.panels.ParsePanelLink(target.URL)
	if window > 0 {
		link.From, link.To = now.Add(-window).UnixMilli(), now.UnixMilli()
	} else {
		link.To = parseTimeParam(link.ToRaw, now, now.UnixMilli())
		link.From = parseTimeParam(link.FromRaw, now, link.To-time.Hour.Milliseconds())
		if link.To <= link.From {
			return nil, target.URL, nil, errors.New("Grafana 链接的结束时间须晚于开始时间")
		}
		if link.To-link.From > (24 * time.Hour).Milliseconds() {
			return nil, target.URL, nil, errors.New("Grafana 链接的查询时间范围不能超过 24 小时")
		}
	}
	normalized, _ := url.Parse(target.URL)
	params := normalized.Query()
	params.Set("from", strconv.FormatInt(link.From, 10))
	params.Set("to", strconv.FormatInt(link.To, 10))
	normalized.RawQuery = params.Encode()
	target.URL = normalized.String()
	if c.UsesAnonymousTransport() {
		return c.panels.anonymousPanelEvidence(ctx, link, target.URL)
	}
	ctx, cancel := context.WithTimeout(ctx, c.transport.HTTPClient.Timeout)
	defer cancel()

	dashboard, err := c.panels.fetchDashboard(ctx, link)
	if err != nil {
		return nil, target.URL, nil, err
	}
	var findPanel func([]panel) *panel
	findPanel = func(panels []panel) *panel {
		for i := range panels {
			if panels[i].ID == link.PanelID {
				return &panels[i]
			}
			if match := findPanel(panels[i].Panels); match != nil {
				return match
			}
		}
		return nil
	}
	p := findPanel(dashboard.Dashboard.Panels)
	if p == nil {
		return nil, target.URL, nil, errors.New("未找到面板配置")
	}
	type queryResult struct {
		index    int
		status   PanelQueryStatus
		evidence *vision.Evidence
	}
	results := make([]queryResult, 0, len(p.Targets))
	for i, spec := range p.Targets {
		if spec.Hide || spec.Type == "math" || datasourceType(spec.Datasource) == "__expr__" {
			continue
		}
		results = append(results, queryResult{index: i, status: PanelQueryStatus{Ref: firstNonEmpty(spec.RefID, strconv.Itoa(i))}})
	}
	if len(results) == 0 {
		return nil, target.URL, nil, ErrNoQueries
	}
	if len(results) > 32 {
		return nil, target.URL, nil, errors.New("面板超过 32 条可执行查询")
	}
	workers := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(r *queryResult) {
			defer wg.Done()
			select {
			case workers <- struct{}{}:
				defer func() { <-workers }()
			case <-ctx.Done():
				r.status.Status = "failed"
				return
			}
			query := target
			query.QueryIndex = r.index
			evidence, _, err := c.Evidence(ctx, query, 0)
			switch {
			case errors.Is(err, ErrNoData):
				r.status.Status = "empty"
			case err != nil:
				r.status.Status = "failed"
			default:
				r.evidence, r.status.Status = evidence, "ok"
			}
		}(&results[i])
	}
	wg.Wait()

	report := &vision.Evidence{Title: p.Title, ChartType: "dashboard", TimeRange: link.RangeLabel(), SourceURL: target.URL}
	statuses := make([]PanelQueryStatus, 0, len(results))
	var missing []string
	var failed int
	for _, result := range results {
		label := result.status.Ref
		statuses = append(statuses, result.status)
		if result.evidence == nil {
			missing = append(missing, label+"："+result.status.Status)
			if result.status.Status == "failed" {
				failed++
			}
			continue
		}
		for _, row := range result.evidence.Table {
			row["查询"] = label
			report.Table = append(report.Table, row)
		}
		for _, fact := range result.evidence.Facts {
			report.Facts = append(report.Facts, "查询 "+label+"："+fact)
		}
		report.Series = append(report.Series, result.evidence.Series...)
		for _, curve := range result.evidence.Curves {
			curve.Name = "查询 " + label + " " + curve.Name
			report.Curves = append(report.Curves, curve)
		}
		for _, fact := range result.evidence.CurveFacts {
			report.CurveFacts = append(report.CurveFacts, "查询 "+label+" "+fact)
		}
	}
	if len(report.Table) == 0 {
		if failed > 0 {
			return nil, target.URL, statuses, errors.New("Grafana MCP 未能返回可用序列，部分或全部查询失败")
		}
		return nil, target.URL, statuses, ErrNoData
	}
	report.Notes = fmt.Sprintf("数据来源：Grafana MCP；看板 %s，面板 %d；执行了 %d 条面板查询", dashboard.Dashboard.Title, p.ID, len(statuses))
	if len(missing) > 0 {
		report.Notes += "；未取到数据的查询（empty 无数据，failed 失败）：" + strings.Join(missing, "、")
	}
	return report, target.URL, statuses, nil
}
