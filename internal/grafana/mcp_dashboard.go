package grafana

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type PanelOption struct {
	ID         int    `json:"id"`
	Title      string `json:"title"`
	Group      string `json:"group"`
	QueryCount int    `json:"query_count"`
	Selectable bool   `json:"selectable"`
}

type DashboardPanels struct {
	DefaultBucket string        `json:"-"`
	Title         string        `json:"title"`
	Panels        []PanelOption `json:"panels"`
}

func (c *MCPClient) ValidateDashboardLink(kbID uuid.UUID, raw string) (*PanelLink, error) {
	if !c.HasScope(kbID) {
		if c.UsesAnonymousTransport() {
			return nil, ErrDestinationNotAllowed
		}
		return nil, errors.New("这个知识库还没有管理员授权的 Grafana 看板")
	}
	link, err := c.panels.ParsePanelLink(raw)
	if errors.Is(err, errInvalidGrafanaVariables) {
		return nil, err
	}
	if len(raw) > 4096 || err != nil || !c.inDashboardScope(kbID, link, false) {
		if c.UsesAnonymousTransport() {
			return nil, errors.New("请粘贴完整的 Grafana 看板链接，并核对组织与设备变量")
		}
		return nil, errors.New("请粘贴已授权的 Grafana 看板链接，并核对组织与设备变量")
	}
	return link, nil
}

// ListDashboardPanels calls the dashboard tool because panel query metadata is
// flattened to queries and does not include reliable panel IDs in MCP 2.5.
func (c *MCPClient) ListDashboardPanels(ctx context.Context, link *PanelLink) (*DashboardPanels, error) {
	if c.UsesAnonymousTransport() {
		dashboard, err := c.panels.fetchDashboard(ctx, link)
		if err != nil {
			return nil, err
		}
		return dashboardPanelOptions(*dashboard, true), nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.transport.HTTPClient.Timeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "ai-knowledge", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, c.transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connect Grafana MCP: %w", err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_dashboard_by_uid", Arguments: map[string]any{"uid": link.DashboardUID},
	})
	if err != nil {
		return nil, fmt.Errorf("get_dashboard_by_uid: %w", err)
	}
	if result.IsError {
		return nil, errors.New("Grafana MCP could not load the dashboard")
	}
	var raw []byte
	if result.StructuredContent != nil {
		raw, err = json.Marshal(result.StructuredContent)
	} else if len(result.Content) > 0 {
		if t, ok := result.Content[0].(*mcp.TextContent); ok {
			raw = []byte(t.Text)
		}
	}
	var dashboard struct {
		dashboardResponse
		IsV2 bool `json:"isV2"`
	}
	if err != nil || json.Unmarshal(raw, &dashboard) != nil {
		return nil, errors.New("invalid Grafana MCP dashboard response")
	}
	if dashboard.IsV2 {
		return nil, errors.New("Grafana dashboard schema v2 is not supported by panel selection")
	}
	return dashboardPanelOptions(dashboard.dashboardResponse, false), nil
}

func dashboardPanelOptions(dashboard dashboardResponse, direct bool) *DashboardPanels {
	out := &DashboardPanels{Title: dashboard.Dashboard.Title, Panels: []PanelOption{}}
	for _, variable := range dashboard.Dashboard.Templating.List {
		if variable.Name != "bucket" {
			continue
		}
		var value string
		if json.Unmarshal(variable.Current.Value, &value) == nil && anonymousVariable.MatchString(value) {
			out.DefaultBucket = value
		}
		break
	}
	var walk func([]panel, string)
	walk = func(items []panel, group string) {
		for _, item := range items {
			if item.Type == "row" {
				walk(item.Panels, item.Title)
				group = item.Title
				continue
			}
			if item.ID <= 0 || len(item.Targets) == 0 {
				continue
			}
			option := PanelOption{ID: item.ID, Title: firstNonEmpty(strings.TrimSpace(item.Title), fmt.Sprintf("面板 %d", item.ID)), Group: group}
			for _, spec := range item.Targets {
				if spec.Hide || spec.Type == "math" || datasourceType(spec.Datasource) == "__expr__" {
					continue
				}
				influx := datasourceType(spec.Datasource) == "influxdb" ||
					(len(spec.Datasource) == 0 && datasourceType(item.Datasource) == "influxdb")
				if direct && (!influx || strings.TrimSpace(spec.Query) == "" && strings.TrimSpace(spec.Expr) == "") {
					continue
				}
				option.QueryCount++
				option.Selectable = option.Selectable || influx
			}
			if option.QueryCount > 0 {
				option.Selectable = option.Selectable && option.QueryCount <= 32
				out.Panels = append(out.Panels, option)
			}
		}
	}
	walk(dashboard.Dashboard.Panels, "")
	return out
}

func PanelURLFromDashboard(raw string, panelID int) (string, error) {
	link, err := url.Parse(raw)
	if err != nil || panelID <= 0 {
		return "", errors.New("面板编号或看板链接无效")
	}
	q := link.Query()
	q.Del("panelId")
	q.Set("viewPanel", strconv.Itoa(panelID))
	link.RawQuery = q.Encode()
	return link.String(), nil
}
