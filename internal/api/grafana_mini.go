package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

const maxGrafanaMiniPanels = 50

func (s *Server) listGrafanaMiniDashboards(c *gin.Context) {
	kb, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.Knowledge.Authorize(ctx, currentUserID(c), kb); err != nil {
		s.serviceError(c, err)
		return
	}
	rows := []model.KnowledgeBaseGrafanaMiniDashboard{}
	if err := s.DB.WithContext(ctx).Where("knowledge_base_id = ?", kb).Order("name, id").Find(&rows).Error; err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": rows})
}

func (s *Server) createGrafanaMiniDashboard(c *gin.Context) {
	s.saveGrafanaMiniDashboard(c, true)
}

func (s *Server) updateGrafanaMiniDashboard(c *gin.Context) {
	s.saveGrafanaMiniDashboard(c, false)
}

func (s *Server) saveGrafanaMiniDashboard(c *gin.Context, create bool) {
	kb, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.Knowledge.AuthorizeOwner(ctx, currentUserID(c), kb); err != nil {
		s.serviceError(c, err)
		return
	}
	id := uuid.New()
	if !create {
		id, ok = parseUUIDParam(c, "miniID")
		if !ok {
			return
		}
	}
	s = s.bindGrafanaScopes(c, kb)
	if s == nil {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	var input struct {
		Name         string   `json:"name"`
		DashboardURL string   `json:"dashboard_url"`
		PanelIDs     []int    `json:"panel_ids"`
		Keywords     []string `json:"keywords"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		s.badRequest(c, "mini Dashboard 配置格式错误")
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 64 {
		s.badRequest(c, "mini Dashboard 名称需为 1–64 个字符")
		return
	}
	if len(input.PanelIDs) < 1 || len(input.PanelIDs) > maxGrafanaMiniPanels {
		s.badRequest(c, fmt.Sprintf("请选择 1–%d 个面板", maxGrafanaMiniPanels))
		return
	}
	keywords, err := grafanaQuestionKeywords(input.Keywords)
	if err != nil || len(keywords) == 0 {
		s.badRequest(c, "请填写 1–12 个关键词，每个不超过 40 个字符")
		return
	}
	raw := strings.TrimSpace(input.DashboardURL)
	link, err := s.GrafanaMCP.ValidateDashboardLink(kb, raw)
	if err != nil {
		s.badRequest(c, err.Error())
		return
	}
	compact, err := s.GrafanaMCP.CompactDashboardURL(kb, raw)
	if err != nil {
		s.badRequest(c, err.Error())
		return
	}
	catalogue, err := s.GrafanaMCP.ListDashboardPanels(ctx, link)
	if err != nil {
		if errors.Is(err, grafana.ErrDestinationNotAllowed) {
			s.badRequest(c, grafana.ErrDestinationNotAllowed.Error())
			return
		}
		s.Log.Warn().Err(err).Msg("Grafana mini dashboard listing failed")
		fail(c, http.StatusBadGateway, "grafana_panel_list_failed", "无法核对看板面板，未保存 mini Dashboard")
		return
	}
	titles := make(map[int]string, len(catalogue.Panels))
	for _, panel := range catalogue.Panels {
		if panel.Selectable {
			titles[panel.ID] = panel.Title
		}
	}
	panels := make([]model.GrafanaMiniPanel, 0, len(input.PanelIDs))
	for _, id := range input.PanelIDs {
		title, found := titles[id]
		if !found {
			s.badRequest(c, "面板不可查询、已移除或重复，请重新选择")
			return
		}
		panels = append(panels, model.GrafanaMiniPanel{ID: id, Title: title})
		delete(titles, id)
	}
	row := model.KnowledgeBaseGrafanaMiniDashboard{ID: id, KnowledgeBaseID: kb, Name: input.Name, DashboardURL: compact, Keywords: keywords, Panels: panels}
	var result *gorm.DB
	status := http.StatusOK
	if create {
		result = s.DB.WithContext(ctx).Create(&row)
		status = http.StatusCreated
	} else {
		result = s.DB.WithContext(ctx).Model(&model.KnowledgeBaseGrafanaMiniDashboard{}).
			Where("knowledge_base_id = ? AND id = ?", kb, id).
			Select("name", "dashboard_url", "panels", "keywords").Updates(&row)
	}
	var pgErr *pgconn.PgError
	if errors.As(result.Error, &pgErr) && pgErr.Code == "23505" {
		fail(c, http.StatusConflict, CodeConflict, "mini Dashboard 名称已存在")
		return
	}
	if result.Error != nil {
		s.internalError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		fail(c, http.StatusNotFound, CodeNotFound, "mini Dashboard 不存在")
		return
	}
	c.JSON(status, row)
}

func (s *Server) deleteGrafanaMiniDashboard(c *gin.Context) {
	kb, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	id, ok := parseUUIDParam(c, "miniID")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.Knowledge.AuthorizeOwner(ctx, currentUserID(c), kb); err != nil {
		s.serviceError(c, err)
		return
	}
	result := s.DB.WithContext(ctx).Where("knowledge_base_id = ? AND id = ?", kb, id).
		Delete(&model.KnowledgeBaseGrafanaMiniDashboard{})
	if result.Error != nil {
		s.internalError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		fail(c, http.StatusNotFound, CodeNotFound, "mini Dashboard 不存在")
		return
	}
	c.Status(http.StatusNoContent)
}
