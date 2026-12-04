package api

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type grafanaTargetView struct {
	QuestionKeywords []string `json:"question_keywords"`
	Alias            string   `json:"alias"`
	URL              string   `json:"url"`
	QueryIndex       int      `json:"query_index"`
	Editable         bool     `json:"editable"`
}

type grafanaTargetInput struct {
	QuestionKeywords []string  `json:"question_keywords"`
	Alias            string    `json:"alias"`
	URL              string    `json:"url"`
	QueryIndex       int       `json:"query_index"`
	FixedVars        *[]string `json:"fixed_vars"`
}

func (s *Server) grafanaTargets(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx, user := c.Request.Context(), currentUserID(c)
	if err := s.Knowledge.Authorize(ctx, user, id); err != nil {
		s.serviceError(c, err)
		return
	}

	s = s.bindGrafanaScopes(c, id)
	if s == nil {
		return
	}
	aliases := s.GrafanaMCP.Aliases(id)
	targets := []grafanaTargetView{}
	canConfigure := false
	if s.GrafanaMCP != nil {
		switch err := s.Knowledge.AuthorizeOwner(ctx, user, id); {
		case err == nil:
			canConfigure = true
		case errors.Is(err, knowledge.ErrForbidden):
		default:
			s.serviceError(c, err)
			return
		}
	}
	canManage := canConfigure && s.GrafanaMCP.HasScope(id)
	if s.GrafanaMCP.HasScope(id) {
		if canManage {
			for _, alias := range aliases {
				t, _ := s.GrafanaMCP.Target(id, alias)
				targets = append(targets, grafanaTargetView{Alias: alias, URL: t.URL, QueryIndex: t.QueryIndex})
			}
		}

		var rows []model.KnowledgeBaseGrafanaTarget
		if err := s.DB.WithContext(ctx).Where("knowledge_base_id = ?", id).Find(&rows).Error; err != nil {
			s.internalError(c, err)
			return
		}
		for _, row := range rows {
			target := grafana.MCPTarget{KnowledgeID: id, Alias: row.Alias, URL: row.URL, QueryIndex: row.QueryIndex}
			if s.GrafanaMCP.ValidateManagedTarget(target) == nil {
				aliases = append(aliases, row.Alias)
			}
			// Owners can still amend or remove entries whose previously approved scope has changed.
			if canManage {
				targets = append(targets, grafanaTargetView{Alias: row.Alias, URL: row.URL, QueryIndex: row.QueryIndex, Editable: true, QuestionKeywords: row.QuestionKeywords})
			}
		}
		sort.Strings(aliases)
		sort.SliceStable(targets, func(i, j int) bool { return targets[i].Alias < targets[j].Alias })
	}

	c.JSON(http.StatusOK, gin.H{"items": aliases, "targets": targets, "can_manage": canManage, "can_configure": canConfigure})
}

func (s *Server) createGrafanaTarget(c *gin.Context) { s.saveGrafanaTarget(c, true) }
func (s *Server) updateGrafanaTarget(c *gin.Context) { s.saveGrafanaTarget(c, false) }

func (s *Server) saveGrafanaTarget(c *gin.Context, create bool) {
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
	var input grafanaTargetInput
	if err := c.ShouldBindJSON(&input); err != nil {
		s.badRequest(c, "面板配置格式错误")
		return
	}
	alias := strings.TrimSpace(input.Alias)
	if !create {
		alias = c.Param("alias")
	}
	url := strings.TrimSpace(input.URL)
	target := grafana.MCPTarget{KnowledgeID: id, Alias: alias, URL: url, QueryIndex: input.QueryIndex}
	if input.FixedVars != nil {
		var err error
		url, err = s.GrafanaMCP.CompactTargetURL(target, *input.FixedVars)
		if err != nil {
			s.badRequest(c, err.Error())
			return
		}
	} else if err := s.GrafanaMCP.ValidateManagedTarget(target); err != nil {
		s.badRequest(c, err.Error())
		return
	}

	keywords, err := grafanaQuestionKeywords(input.QuestionKeywords)
	if err != nil {
		s.badRequest(c, err.Error())
		return
	}

	record := model.KnowledgeBaseGrafanaTarget{KnowledgeBaseID: id, Alias: alias, URL: url, QueryIndex: input.QueryIndex, QuestionKeywords: keywords}
	var result *gorm.DB
	if create {
		result = s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(
			&record,
		)
	} else {
		result = s.DB.WithContext(ctx).Model(&model.KnowledgeBaseGrafanaTarget{}).
			Where("knowledge_base_id = ? AND alias = ?", id, alias).
			Select("url", "query_index", "question_keywords").Updates(&record)
	}
	if result.Error != nil {
		s.internalError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		if create {
			fail(c, http.StatusConflict, CodeConflict, "面板别名已存在")
		} else {
			fail(c, http.StatusNotFound, CodeNotFound, "面板绑定不存在")
		}
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) deleteGrafanaTarget(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if err := s.Knowledge.AuthorizeOwner(ctx, currentUserID(c), id); err != nil {
		s.serviceError(c, err)
		return
	}
	result := s.DB.WithContext(ctx).Where("knowledge_base_id = ? AND alias = ?", id, c.Param("alias")).
		Delete(&model.KnowledgeBaseGrafanaTarget{})
	if result.Error != nil {
		s.internalError(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		fail(c, http.StatusNotFound, CodeNotFound, "面板绑定不存在")
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) findGrafanaTarget(ctx context.Context, id uuid.UUID, alias string) (grafana.MCPTarget, bool, error) {
	if target, ok := s.GrafanaMCP.Target(id, alias); ok {
		return target, true, nil
	}
	if !s.GrafanaMCP.HasScope(id) {
		return grafana.MCPTarget{}, false, nil
	}

	var row model.KnowledgeBaseGrafanaTarget
	err := s.DB.WithContext(ctx).Where("knowledge_base_id = ? AND alias = ?", id, alias).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return grafana.MCPTarget{}, false, nil
	}
	if err != nil {
		return grafana.MCPTarget{}, false, err
	}
	target := grafana.MCPTarget{KnowledgeID: id, Alias: alias, URL: row.URL, QueryIndex: row.QueryIndex}
	return target, s.GrafanaMCP.ValidateManagedTarget(target) == nil, nil
}
