package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func grafanaQuestionKeywords(input []string) ([]string, error) {
	keywords := []string{}
	seen := map[string]bool{}
	for _, word := range input {
		word = strings.TrimSpace(word)
		key := strings.ToLower(word)
		if word == "" || seen[key] {
			continue
		}
		if utf8.RuneCountInString(word) > 40 || len(keywords) >= 12 {
			return nil, errors.New("每个模板最多填写 12 个问题关键词，每个不超过 40 个字符")
		}
		keywords = append(keywords, word)
		seen[key] = true
	}
	return keywords, nil
}

func (s *Server) grafanaPanelOptions(c *gin.Context) {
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
		URL string `json:"url"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		s.badRequest(c, "看板链接格式错误")
		return
	}
	link, err := s.GrafanaMCP.ValidateDashboardLink(id, strings.TrimSpace(input.URL))
	if err != nil {
		s.badRequest(c, err.Error())
		return
	}
	panels, err := s.GrafanaMCP.ListDashboardPanels(ctx, link)
	if err != nil {
		if errors.Is(err, grafana.ErrDestinationNotAllowed) {
			s.badRequest(c, grafana.ErrDestinationNotAllowed.Error())
			return
		}
		s.Log.Warn().Err(err).Msg("Grafana panel listing failed")
		fail(c, http.StatusBadGateway, "grafana_panel_list_failed", "无法读取 Grafana 面板列表，请检查连接、看板权限和链接。")
		return
	}
	c.JSON(http.StatusOK, panels)
}

func (s *Server) createGrafanaTargetBatch(c *gin.Context) {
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
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 80<<10)
	var input struct {
		URL       string   `json:"url"`
		FixedVars []string `json:"fixed_vars"`
		Panels    []struct {
			ID       int      `json:"id"`
			Alias    string   `json:"alias"`
			Keywords []string `json:"question_keywords"`
		} `json:"panels"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || len(input.Panels) == 0 || len(input.Panels) > 20 {
		s.badRequest(c, "单次请选择 1–20 个面板")
		return
	}
	raw := strings.TrimSpace(input.URL)
	link, err := s.GrafanaMCP.ValidateDashboardLink(id, raw)
	if err != nil {
		s.badRequest(c, err.Error())
		return
	}
	dashboard, err := s.GrafanaMCP.ListDashboardPanels(ctx, link)
	if err != nil {
		if errors.Is(err, grafana.ErrDestinationNotAllowed) {
			s.badRequest(c, grafana.ErrDestinationNotAllowed.Error())
			return
		}
		s.Log.Warn().Err(err).Msg("Grafana batch panel listing failed")
		fail(c, http.StatusBadGateway, "grafana_panel_list_failed", "无法重新核对所选面板，未保存绑定。")
		return
	}
	allowed := map[int]bool{}
	for _, panel := range dashboard.Panels {
		allowed[panel.ID] = panel.Selectable
	}
	seenIDs := map[int]bool{}
	seenAliases := map[string]bool{}
	rows := make([]model.KnowledgeBaseGrafanaTarget, 0, len(input.Panels))
	for _, panel := range input.Panels {
		alias := strings.TrimSpace(panel.Alias)
		if !allowed[panel.ID] || seenIDs[panel.ID] || seenAliases[alias] {
			s.badRequest(c, "所选面板必须可查询，且面板和别名不能重复")
			return
		}
		url, err := grafana.PanelURLFromDashboard(raw, panel.ID)
		if err != nil {
			s.badRequest(c, err.Error())
			return
		}
		url, err = s.GrafanaMCP.CompactTargetURL(grafana.MCPTarget{KnowledgeID: id, Alias: alias, URL: url}, input.FixedVars)
		if err != nil {
			s.badRequest(c, err.Error())
			return
		}
		keywords, err := grafanaQuestionKeywords(panel.Keywords)
		if err != nil {
			s.badRequest(c, err.Error())
			return
		}
		seenIDs[panel.ID], seenAliases[alias] = true, true
		rows = append(rows, model.KnowledgeBaseGrafanaTarget{KnowledgeBaseID: id, Alias: alias, URL: url, QuestionKeywords: keywords})
	}

	conflict := errors.New("面板别名已存在")
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(rows)) {
			return conflict
		}
		return nil
	})
	if errors.Is(err, conflict) {
		fail(c, http.StatusConflict, CodeConflict, "批次中有面板别名已存在，未新增任何模板")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"count": len(rows)})
}
