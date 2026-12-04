package grafana

import (
	"context"
	"errors"
	"fmt"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
)

// anonymousPanelEvidence submits the selected panel's enabled queries together
// to the Grafana instance in the pasted link and retains their individual status.
func (c *Client) anonymousPanelEvidence(ctx context.Context, link *PanelLink, source string) (*vision.Evidence, string, []PanelQueryStatus, error) {
	dashboard, err := c.fetchDashboard(ctx, link)
	if err != nil {
		return nil, source, nil, err
	}
	queryClient := *c
	queryClient.maxQueries = 33
	plans := queryClient.buildQueries(dashboard, link, "")
	if len(plans) == 0 {
		return nil, source, nil, ErrNoQueries
	}
	if len(plans) > 32 {
		return nil, source, nil, errors.New("面板超过 32 条可执行查询")
	}
	outcomes := c.runQueries(ctx, link, plans)
	report := &vision.Evidence{Title: plans[0].panel, ChartType: "dashboard", TimeRange: link.RangeLabel(), SourceURL: source}
	statuses := make([]PanelQueryStatus, 0, len(outcomes))
	var failed int
	for _, outcome := range outcomes {
		status := PanelQueryStatus{Ref: outcome.plan.ref, Status: "empty"}
		if outcome.err != "" {
			status.Status = "failed"
			failed++
		} else if len(outcome.frames) != 0 {
			part := buildEvidence(report.Title, link, nil, []queryOutcome{outcome}, nil, nil, "Grafana API")
			for _, row := range part.Table {
				row["查询"] = status.Ref
				report.Table = append(report.Table, row)
			}
			report.Facts = append(report.Facts, part.Facts...)
			report.Series = append(report.Series, part.Series...)
			report.CurveFacts = append(report.CurveFacts, part.CurveFacts...)
			report.Curves = append(report.Curves, part.Curves...)
			if len(part.Table) != 0 {
				status.Status = "ok"
			}
		}
		statuses = append(statuses, status)
	}
	if len(report.Table) == 0 {
		if failed > 0 {
			return nil, source, statuses, errors.New("Grafana 匿名查询未返回可用序列")
		}
		return nil, source, statuses, ErrNoData
	}
	report.Notes = fmt.Sprintf("数据来源：Grafana 匿名 API。看板 %s，面板 %d，共执行 %d 条查询，%d 条失败", dashboard.Dashboard.Title, link.PanelID, len(statuses), failed)
	return report, source, statuses, nil
}
