package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/gin-gonic/gin"
)

type grafanaPreviewRow struct {
	Query   string `json:"query"`
	Field   string `json:"field"`
	Unit    string `json:"unit"`
	Last    string `json:"last"`
	Min     string `json:"min"`
	Max     string `json:"max"`
	Samples string `json:"samples"`
	LastAt  string `json:"last_at"`
}

// testGrafanaTarget checks an unsaved query without creating a binding or a message.
func (s *Server) testGrafanaTarget(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.Knowledge.AuthorizeOwner(ctx, currentUserID(c), id); err != nil {
		s.serviceError(c, err)
		return
	}

	s = s.bindGrafanaScopes(c, id)
	if s == nil {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	var input struct {
		URL           string `json:"url"`
		WindowMinutes int    `json:"window_minutes"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		s.badRequest(c, "测试参数格式错误")
		return
	}
	switch input.WindowMinutes {
	case 15, 60, 180, 360:
	default:
		s.badRequest(c, "请选择 15 分钟、1 小时、3 小时或 6 小时")
		return
	}
	target := grafana.MCPTarget{KnowledgeID: id, URL: strings.TrimSpace(input.URL), QueryIndex: 0}
	if err := s.GrafanaMCP.ValidateManagedPanel(target); err != nil {
		s.badRequest(c, err.Error())
		return
	}

	queryCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	evidence, _, queries, err := s.GrafanaMCP.PanelEvidence(queryCtx, target, time.Duration(input.WindowMinutes)*time.Minute)
	if errors.Is(err, grafana.ErrNoData) {
		c.JSON(http.StatusOK, gin.H{"status": "empty", "rows": []grafanaPreviewRow{}, "queries": queries})
		return
	}
	if err != nil {
		if errors.Is(err, grafana.ErrDestinationNotAllowed) {
			s.badRequest(c, grafana.ErrDestinationNotAllowed.Error())
			return
		}
		s.Log.Warn().Err(err).Msg("Grafana preview failed")
		if len(queries) > 0 {
			c.JSON(http.StatusOK, gin.H{"status": "failed", "rows": []grafanaPreviewRow{}, "queries": queries})
			return
		}
		fail(c, http.StatusBadGateway, "grafana_query_failed", "Grafana 面板取数失败。请检查面板是否存在、数据源能否访问，再试一次。")
		return
	}

	rows := make([]grafanaPreviewRow, 0, len(evidence.Table))
	for _, item := range evidence.Table {
		rows = append(rows, grafanaPreviewRow{
			Query: item["查询"], Field: item["字段"], Unit: item["单位"], Last: item["最后值"],
			Min: item["最小"], Max: item["最大"], Samples: item["样本数"], LastAt: item["最后时间"],
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"status": "ok", "title": evidence.Title, "time_range": evidence.TimeRange,
		"rows": rows, "queries": queries,
	})
}
