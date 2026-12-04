package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type grafanaScopeOption struct {
	ID           uuid.UUID `json:"id"`
	DashboardURL string    `json:"dashboard_url"`
	Source       string    `json:"source"`
}

// Re-read grants for each operation so updates take effect across API replicas.
func (s *Server) withGrafanaScopes(ctx context.Context, kbID uuid.UUID) (*Server, error) {
	if s.GrafanaMCP == nil || s.GrafanaMCP.AnonymousEnabled() {
		return s, nil
	}
	var urls []string
	if err := s.DB.WithContext(ctx).Model(&model.KnowledgeBaseGrafanaScope{}).
		Where("knowledge_base_id = ?", kbID).Pluck("dashboard_url", &urls).Error; err != nil {
		return nil, err
	}
	client, err := s.GrafanaMCP.WithDashboardScopes(kbID, urls)
	if err != nil {
		return nil, err
	}
	view := *s
	view.GrafanaMCP = client
	return &view, nil
}

func (s *Server) bindGrafanaScopes(c *gin.Context, kbID uuid.UUID) *Server {
	scoped, err := s.withGrafanaScopes(c.Request.Context(), kbID)
	if err != nil {
		s.internalError(c, err)
	}
	return scoped
}

func (s *Server) listGrafanaScopes(c *gin.Context) {
	kb, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx, user := c.Request.Context(), currentUserID(c)
	if err := s.Knowledge.AuthorizeOwner(ctx, user, kb); err != nil {
		s.serviceError(c, err)
		return
	}
	items := []model.KnowledgeBaseGrafanaScope{}
	if err := s.DB.WithContext(ctx).Where("knowledge_base_id = ?", kb).Order("dashboard_url").Find(&items).Error; err != nil {
		s.internalError(c, err)
		return
	}

	sources := []grafanaScopeOption{}
	err := s.DB.WithContext(ctx).Table("knowledge_base_grafana_scopes AS scope").
		Select("scope.id, scope.dashboard_url, kb.name AS source").
		Joins("JOIN knowledge_bases kb ON kb.id = scope.knowledge_base_id").
		Where("kb.owner_id = ? AND kb.id <> ?", user, kb).
		Where("NOT EXISTS (SELECT 1 FROM knowledge_base_grafana_scopes current_scope WHERE current_scope.knowledge_base_id = ? AND current_scope.dashboard_url = scope.dashboard_url)", kb).
		Order("kb.name, scope.dashboard_url").Scan(&sources).Error
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "available": sources})
}

func (s *Server) addGrafanaScope(c *gin.Context) {
	kb, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx, user := c.Request.Context(), currentUserID(c)
	if err := s.Knowledge.AuthorizeOwner(ctx, user, kb); err != nil {
		s.serviceError(c, err)
		return
	}
	if s.GrafanaMCP == nil {
		s.badRequest(c, "Grafana MCP 尚未启用")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	var input struct {
		SourceID uuid.UUID `json:"source_id"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.SourceID == uuid.Nil {
		s.badRequest(c, "请选择一个已授权的 Grafana 范围")
		return
	}

	// A scope is reusable only from a knowledge base owned by the caller.
	// Requests cannot introduce a URL or widen an existing grant.
	var source model.KnowledgeBaseGrafanaScope
	err := s.DB.WithContext(ctx).Table("knowledge_base_grafana_scopes AS scope").Select("scope.*").
		Joins("JOIN knowledge_bases kb ON kb.id = scope.knowledge_base_id").
		Where("scope.id = ? AND kb.owner_id = ? AND kb.id <> ?", input.SourceID, user, kb).Take(&source).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		fail(c, http.StatusNotFound, CodeNotFound, "所选授权范围不存在或不可复用")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	client, err := s.GrafanaMCP.WithDashboardScopes(kb, []string{source.DashboardURL})
	if err == nil {
		_, err = client.ValidateDashboardLink(kb, source.DashboardURL)
	}
	if err != nil {
		s.badRequest(c, "所选授权范围的 Grafana 地址不可用")
		return
	}
	row := model.KnowledgeBaseGrafanaScope{ID: uuid.New(), KnowledgeBaseID: kb, DashboardURL: source.DashboardURL}
	result := s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		s.internalError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		fail(c, http.StatusConflict, CodeConflict, "此知识库已添加该授权范围")
		return
	}
	c.JSON(http.StatusCreated, row)
}

func (s *Server) deleteGrafanaScope(c *gin.Context) {
	kb, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	scope, ok := parseUUIDParam(c, "scopeID")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.Knowledge.AuthorizeOwner(ctx, currentUserID(c), kb); err != nil {
		s.serviceError(c, err)
		return
	}
	result := s.DB.WithContext(ctx).Where("knowledge_base_id = ? AND id = ?", kb, scope).
		Delete(&model.KnowledgeBaseGrafanaScope{})
	if result.Error != nil {
		s.internalError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		fail(c, http.StatusNotFound, CodeNotFound, "授权范围不存在")
		return
	}
	c.Status(http.StatusNoContent)
}
