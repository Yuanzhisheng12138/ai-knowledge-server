package grafana

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type MCPTarget struct {
	Alias                string    `json:"alias"`
	KnowledgeID          uuid.UUID `json:"knowledge_base_id"`
	URL                  string    `json:"url"`
	QueryIndex           int       `json:"query_index"`
	TroubleshootingScope string    `json:"-"`
	MiniDashboard        string    `json:"-"`
}

type MCPClient struct {
	transport       *mcp.StreamableClientTransport
	targets         map[uuid.UUID]map[string]MCPTarget
	scopes          map[uuid.UUID][]*PanelLink
	panels          *Client
	anonymousOrigin string
	anonymousHost   string
	anonymousOrg    string
}

// Only admit ordinary dashboard variable values on the anonymous path. In
// particular do not pass quote, backslash, or query syntax to interpolation.
var anonymousVariable = regexp.MustCompile(`^[\p{L}\p{N} _.#:@-]{1,256}$`)
var anonymousVariableName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var targetAlias = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}_-]{0,63}$`)

func NewMCP(cfg config.GrafanaConfig, panels *Client) (*MCPClient, error) {
	if strings.TrimSpace(cfg.MCPURL) == "" {
		return nil, nil
	}
	endpoint, err := url.Parse(cfg.MCPURL)
	if err != nil || endpoint == nil || !endpoint.IsAbs() || endpoint.Hostname() == "" ||
		(endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil {
		return nil, errors.New("GRAFANA_MCP_URL must be an HTTP(S) endpoint without credentials")
	}

	var anonymousOrigin, anonymousHost, anonymousOrg string
	if raw := strings.TrimSpace(cfg.MCPAnonymousURL); raw != "" && !cfg.MCPUpstreamAuth {
		u, err := url.Parse(raw)
		if err != nil || u == nil || u.Hostname() == "" || u.User != nil ||
			(u.Scheme != "http" && u.Scheme != "https") || (u.Path != "" && u.Path != "/") || u.Fragment != "" {
			return nil, errors.New("GRAFANA_MCP_ANONYMOUS_URL must be a Grafana origin without credentials")
		}
		anonymousHost = strings.ToLower(u.Hostname())
		anonymousOrigin = u.Scheme + "://" + strings.ToLower(u.Host)
		anonymousOrg = firstNonEmpty(u.Query().Get("orgId"), "1")
		if id, err := strconv.Atoi(anonymousOrg); err != nil || id <= 0 {
			return nil, errors.New("invalid Grafana anonymous organization ID")
		}
	}

	var entries []MCPTarget
	if strings.TrimSpace(cfg.MCPTargets) != "" {
		if err := json.Unmarshal([]byte(cfg.MCPTargets), &entries); err != nil {
			return nil, fmt.Errorf("parse GRAFANA_MCP_TARGETS: %w", err)
		}
	}
	targets := make(map[uuid.UUID]map[string]MCPTarget)
	scopes := make(map[uuid.UUID][]*PanelLink)
	var upstream string
	addScope := func(kbID uuid.UUID, rawURL string, requirePanel bool) error {
		link, err := panels.ParsePanelLink(rawURL)
		if kbID == uuid.Nil || err != nil || (requirePanel && link.PanelID <= 0) {
			return errors.New("Grafana MCP scope needs a knowledge base and an allowed dashboard URL; fixed targets need a panel ID")
		}
		for _, values := range link.Vars {
			if len(values) != 1 {
				return errors.New("Grafana MCP scopes do not support multi-value variables")
			}
		}
		source := link.BaseURL + " " + link.OrgID
		if upstream != "" && source != upstream {
			return errors.New("Grafana MCP scopes must use one Grafana origin and organization")
		}
		upstream = source
		scopes[kbID] = append(scopes[kbID], link)
		return nil
	}
	if strings.TrimSpace(cfg.MCPScopes) != "" {
		var configured []struct {
			KnowledgeID uuid.UUID `json:"knowledge_base_id"`
			URL         string    `json:"url"`
		}
		if err := json.Unmarshal([]byte(cfg.MCPScopes), &configured); err != nil {
			return nil, fmt.Errorf("parse GRAFANA_MCP_SCOPES: %w", err)
		}
		for _, scope := range configured {
			if err := addScope(scope.KnowledgeID, scope.URL, false); err != nil {
				return nil, fmt.Errorf("GRAFANA_MCP_SCOPES: %w", err)
			}
		}
	}
	for _, entry := range entries {
		if !targetAlias.MatchString(entry.Alias) || entry.KnowledgeID == uuid.Nil || entry.QueryIndex < 0 {
			return nil, errors.New("invalid alias, knowledge_base_id or query_index in GRAFANA_MCP_TARGETS")
		}
		if err := addScope(entry.KnowledgeID, entry.URL, true); err != nil {
			return nil, fmt.Errorf("Grafana MCP target %q: %w", entry.Alias, err)
		}
		if targets[entry.KnowledgeID] == nil {
			targets[entry.KnowledgeID] = make(map[string]MCPTarget)
		}
		if _, exists := targets[entry.KnowledgeID][entry.Alias]; exists {
			return nil, fmt.Errorf("duplicate Grafana MCP target %q in knowledge base", entry.Alias)
		}
		targets[entry.KnowledgeID][entry.Alias] = entry
	}
	httpClient := &http.Client{
		Transport: mcpTransport{token: cfg.MCPToken},
		Timeout:   time.Duration(cfg.TimeoutSeconds) * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &MCPClient{
		transport: &mcp.StreamableClientTransport{
			Endpoint: endpoint.String(), HTTPClient: httpClient, DisableStandaloneSSE: true, MaxRetries: -1,
		},
		targets: targets, scopes: scopes, panels: panels, anonymousOrigin: anonymousOrigin, anonymousHost: anonymousHost, anonymousOrg: anonymousOrg,
	}, nil
}

func (c *MCPClient) Aliases(kbID uuid.UUID) []string {
	aliases := []string{}
	if c != nil {
		for alias := range c.targets[kbID] {
			if _, ok := c.Target(kbID, alias); ok {
				aliases = append(aliases, alias)
			}
		}
		sort.Strings(aliases)
	}
	return aliases
}

func (c *MCPClient) Target(kbID uuid.UUID, alias string) (MCPTarget, bool) {
	if c == nil {
		return MCPTarget{}, false
	}
	target, ok := c.targets[kbID][alias]
	if !ok {
		return target, false
	}
	link, err := c.panels.ParsePanelLink(target.URL)
	return target, err == nil && c.inDashboardScope(kbID, link, true)
}

// WithDashboardScopes reuses the transport while taking a snapshot of this
// knowledge base's stored grants. It never mutates the shared MCP client.
func (c *MCPClient) WithDashboardScopes(kbID uuid.UUID, urls []string) (*MCPClient, error) {
	if c == nil || len(urls) == 0 {
		return c, nil
	}
	out := *c
	out.scopes = maps.Clone(c.scopes)
	scopes := slices.Clone(c.scopes[kbID])
	for _, raw := range urls {
		link, err := c.panels.ParsePanelLink(raw)
		if errors.Is(err, ErrHostNotAllowed) {
			continue
		}
		if err != nil {
			return nil, err
		}
		scopes = append(scopes, link)
	}
	out.scopes[kbID] = scopes
	return &out, nil
}

func (c *MCPClient) WithAnonymousClient(panels *Client) *MCPClient {
	view := &MCPClient{panels: panels, anonymousOrg: "1"}
	if c != nil {
		view.targets = c.targets
	}
	return view
}

func (c *MCPClient) UsesAnonymousTransport() bool {
	return c != nil && c.panels.UsesAnonymousTransport()
}

func (c *MCPClient) AnonymousEnabled() bool {
	return c != nil && (c.UsesAnonymousTransport() || c.anonymousOrigin != "")
}

func (c *MCPClient) HasScope(kbID uuid.UUID) bool {
	if c == nil {
		return false
	}
	if c.UsesAnonymousTransport() {
		return c.panels.Enabled()
	}
	if c.AnonymousEnabled() {
		return hostAllowed(c.anonymousHost, c.panels.hosts)
	}
	for _, scope := range c.scopes[kbID] {
		if _, err := c.panels.ParsePanelLink(scope.BaseURL + "/d/" + scope.DashboardUID); err == nil {
			return true
		}
	}
	return false
}

func (c *MCPClient) sameOrganization(a, b string) bool {
	return a == b || (c.AnonymousEnabled() && firstNonEmpty(a, c.anonymousOrg) == firstNonEmpty(b, c.anonymousOrg))
}

// ValidateManagedTarget limits an editable target to an operator-approved dashboard
// and device scope. Grafana MCP uses a shared service credential across chat users.
func (c *MCPClient) ValidateManagedTarget(target MCPTarget) error {
	if !targetAlias.MatchString(target.Alias) {
		return errors.New("别名需为 1–64 个字符，可用中文、其他字母、数字、连字符或下划线，并以字母或数字开头")
	}
	if _, exists := c.targets[target.KnowledgeID][target.Alias]; exists {
		return errors.New("别名已由环境配置使用")
	}
	return c.validatePanelScope(target, false)
}

// ValidateManagedPanel checks the query scope before previewing or saving a binding.
func (c *MCPClient) ValidateManagedPanel(target MCPTarget) error {
	return c.validatePanelScope(target, true)
}

func (c *MCPClient) validatePanelScope(target MCPTarget, complete bool) error {
	if !c.HasScope(target.KnowledgeID) {
		if c.UsesAnonymousTransport() {
			return ErrDestinationNotAllowed
		}
		return errors.New("这个知识库还没有管理员授权的 Grafana 看板")
	}
	if target.QueryIndex < 0 || target.QueryIndex > 31 {
		return errors.New("查询序号须在 0–31 之间")
	}
	link, err := c.panels.ParsePanelLink(target.URL)
	if errors.Is(err, errInvalidGrafanaVariables) {
		return err
	}
	if len(target.URL) > 4096 || err != nil || link.PanelID <= 0 {
		return errors.New("请填写允许的 Grafana 面板链接，并包含 viewPanel 或 panelId")
	}
	if !c.inDashboardScope(target.KnowledgeID, link, complete) {
		if c.AnonymousEnabled() {
			return errors.New("请使用已配置的 Grafana 实例和组织；变量仅支持单个普通文本值")
		}
		return errors.New("链接需与已授权的看板、组织和设备变量一致，可以更换面板编号")
	}
	return nil
}

func (c *MCPClient) inDashboardScope(kbID uuid.UUID, link *PanelLink, complete bool) bool {
	if c.UsesAnonymousTransport() {
		return validateAnonymousVariables(link, true) == nil && validAnonymousOrganization(link.OrgID)
	}
	if c.AnonymousEnabled() {
		return strings.ToLower(link.BaseURL) == c.anonymousOrigin &&
			c.sameOrganization(link.OrgID, c.anonymousOrg) && validateAnonymousVariables(link, false) == nil
	}
	for _, scope := range c.scopes[kbID] {
		if scope.BaseURL != link.BaseURL || scope.OrgID != link.OrgID || scope.DashboardUID != link.DashboardUID {
			continue
		}
		if complete {
			if maps.EqualFunc(scope.Vars, link.Vars, slices.Equal[[]string]) {
				return true
			}
			continue
		}
		if varsMatch(link.Vars, scope.Vars) {
			return true
		}
	}
	return false
}

type mcpTransport struct{ token string }

func (t mcpTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if t.token != "" {
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// Both the original frames and a tabular copy are returned by Grafana MCP.
	const maxResponse = 16 << 20
	if resp.ContentLength > maxResponse {
		_ = resp.Body.Close()
		return nil, errors.New("Grafana MCP response exceeds 16 MiB")
	}
	resp.Body = boundedMCPBody{Reader: io.LimitReader(resp.Body, maxResponse), Closer: resp.Body}
	return resp, nil
}

type boundedMCPBody struct {
	io.Reader
	io.Closer
}

func (c *MCPClient) Evidence(ctx context.Context, target MCPTarget, window time.Duration) (*vision.Evidence, string, error) {
	link, err := c.panels.ParsePanelLink(target.URL)
	if err != nil {
		return nil, "", err
	}
	if window > 0 {
		now := time.Now().UTC()
		link.From, link.To = now.Add(-window).UnixMilli(), now.UnixMilli()
	}
	start, end := strconv.FormatInt(link.From, 10), strconv.FormatInt(link.To, 10)
	source, err := url.Parse(target.URL)
	if err != nil {
		return nil, "", err
	}
	params := source.Query()
	params.Set("from", start)
	params.Set("to", end)
	source.RawQuery = params.Encode()
	sourceURL := source.String()

	variables := make(map[string]string, len(link.Vars))
	for name, values := range link.Vars {
		variables[name] = values[0]
	}
	ctx, cancel := context.WithTimeout(ctx, c.transport.HTTPClient.Timeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "ai-knowledge", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, c.transport, nil)
	if err != nil {
		return nil, sourceURL, fmt.Errorf("connect Grafana MCP: %w", err)
	}
	defer session.Close()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "run_panel_query",
		Arguments: map[string]any{
			"dashboardUid": link.DashboardUID, "panelIds": []int{link.PanelID},
			"queryIndex": target.QueryIndex, "start": start, "end": end, "variables": variables,
		},
	})
	if err != nil {
		return nil, sourceURL, fmt.Errorf("run_panel_query: %w", err)
	}
	if result.IsError {
		return nil, sourceURL, errors.New("Grafana MCP rejected the panel query")
	}

	var payload struct {
		DashboardUID string `json:"dashboardUid"`
		Results      map[int]struct {
			PanelTitle     string          `json:"panelTitle"`
			DatasourceType string          `json:"datasourceType"`
			Query          string          `json:"query"`
			Results        json.RawMessage `json:"results"`
		} `json:"results"`
		Errors map[int]string `json:"errors"`
	}
	var encoded []byte
	if result.StructuredContent != nil {
		encoded, err = json.Marshal(result.StructuredContent)
	} else if len(result.Content) > 0 {
		if content, ok := result.Content[0].(*mcp.TextContent); ok {
			encoded = []byte(content.Text)
		}
	}
	if err != nil || json.Unmarshal(encoded, &payload) != nil || payload.DashboardUID != link.DashboardUID {
		return nil, sourceURL, errors.New("invalid Grafana MCP response")
	}
	if payload.Errors[link.PanelID] != "" {
		return nil, sourceURL, errors.New("Grafana MCP could not query the configured panel")
	}
	panelResult, ok := payload.Results[link.PanelID]
	if !ok {
		return nil, sourceURL, ErrNoData
	}
	if panelResult.DatasourceType != "influxdb" {
		return nil, sourceURL, fmt.Errorf("Grafana MCP datasource %q is not supported by this adapter", panelResult.DatasourceType)
	}
	var influx struct {
		RawFrames []frame `json:"rawFrames"`
	}
	if err := json.Unmarshal(panelResult.Results, &influx); err != nil {
		return nil, sourceURL, fmt.Errorf("decode InfluxDB frames: %w", err)
	}

	plan := queryPlan{panel: firstNonEmpty(panelResult.PanelTitle, target.Alias), source: panelResult.Query, ref: strconv.Itoa(target.QueryIndex)}
	outcomes := []queryOutcome{{plan: plan, frames: influx.RawFrames}}
	evidence := buildEvidence(plan.panel, link, []queryPlan{plan}, outcomes, nil, nil, "Grafana MCP 实取")
	if len(evidence.Facts) == 0 {
		return nil, sourceURL, ErrNoData
	}
	evidence.SourceURL = sourceURL
	evidence.Notes += fmt.Sprintf("；面板别名：%s；使用已配置的单个查询（序号 %d）", target.Alias, target.QueryIndex)
	return evidence, sourceURL, nil
}
