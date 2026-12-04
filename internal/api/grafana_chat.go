package api

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/observation"
	"github.com/google/uuid"
)

var grafanaChatURL = regexp.MustCompile(`https?://[^\s<>"，。；！？）】]+`)

const maxRoutedGrafanaPanels = 6

type grafanaCandidate struct {
	target   grafana.MCPTarget
	keywords []string
}

func matchGrafanaQuestions(candidates []grafanaCandidate, question string, directPanel bool) ([]grafana.MCPTarget, error) {
	if len(candidates) == 1 && directPanel {
		return []grafana.MCPTarget{candidates[0].target}, nil
	}
	var matches []grafana.MCPTarget
	seen := map[string]bool{}
	question = strings.ToLower(question)
	for _, candidate := range candidates {
		for _, keyword := range candidate.keywords {
			if keyword != "" && strings.Contains(question, strings.ToLower(keyword)) {
				if !seen[candidate.target.URL] {
					matches = append(matches, candidate.target)
					seen[candidate.target.URL] = true
				}
				break
			}
		}
	}
	if len(matches) > maxRoutedGrafanaPanels {
		return nil, errors.New("问题匹配超过 6 个 Grafana 面板，请缩小问题范围或调整模板关键词")
	}
	if len(matches) > 0 {
		return matches, nil
	}
	if len(candidates) == 1 {
		return []grafana.MCPTarget{candidates[0].target}, nil
	}
	return nil, errors.New("这个看板有多个面板模板，请描述要看的指标或故障；也可先从知识库选择一个模板")
}

// A matched attachment is consumed so it does not also run the legacy fetch.
func (s *Server) resolveChatGrafana(ctx context.Context, user, kb uuid.UUID, selected grafana.MCPTarget, content string, inputs []observation.Input) ([]grafana.MCPTarget, int, error) {
	type contextLink struct {
		url        string
		attachment int
	}
	var sources []contextLink
	for i, input := range inputs {
		if input.Kind == model.AttachmentKindLink {
			sources = append(sources, contextLink{url: input.SourceURL, attachment: i})
		}
	}
	for _, raw := range grafanaChatURL.FindAllString(content, 4) {
		sources = append(sources, contextLink{url: strings.TrimRight(raw, ".,;)]"), attachment: -1})
	}
	if selected.Alias != "" {
		for _, source := range sources {
			if s.GrafanaMCP.MatchesContext(selected, source.url, false) {
				target, err := s.GrafanaMCP.ResolvePanelTarget(selected, source.url)
				return []grafana.MCPTarget{target}, source.attachment, err
			}
		}
		target, err := s.GrafanaMCP.ResolvePanelTarget(selected, "")
		return []grafana.MCPTarget{target}, -1, err
	}
	if len(sources) == 0 {
		return nil, -1, nil
	}
	if err := s.Knowledge.Authorize(ctx, user, kb); err != nil {
		return nil, -1, err
	}

	question := grafanaChatURL.ReplaceAllString(content, "")
	var miniDashboards []model.KnowledgeBaseGrafanaMiniDashboard
	if err := s.DB.WithContext(ctx).Where("knowledge_base_id = ?", kb).Order("name, id").Find(&miniDashboards).Error; err != nil {
		s.Log.Error().Err(err).Msg("load Grafana mini dashboards")
		return nil, -1, errors.New("暂时无法读取 mini Dashboard")
	}
	for _, source := range sources {
		targets, found, err := s.resolveMiniDashboard(ctx, miniDashboards, source.url, question)
		if found || err != nil {
			return targets, source.attachment, err
		}
	}

	var rows []model.KnowledgeBaseGrafanaTarget
	if err := s.DB.WithContext(ctx).Where("knowledge_base_id = ?", kb).Order("alias").Find(&rows).Error; err != nil {
		s.Log.Error().Err(err).Msg("load Grafana templates")
		return nil, -1, errors.New("暂时无法读取 Grafana 面板模板")
	}
	for _, source := range sources {
		var candidates []grafanaCandidate
		var unresolved error
		for _, row := range rows {
			configured := grafana.MCPTarget{KnowledgeID: kb, Alias: row.Alias, URL: row.URL, QueryIndex: row.QueryIndex}
			if s.GrafanaMCP.ValidateManagedTarget(configured) != nil ||
				!s.GrafanaMCP.MatchesContext(configured, source.url, true) {
				continue
			}
			target, err := s.GrafanaMCP.ResolvePanelTarget(configured, source.url)
			if err != nil {
				unresolved = err
				continue
			}
			candidates = append(candidates, grafanaCandidate{target: target, keywords: row.QuestionKeywords})
		}
		if len(candidates) > 0 {
			parsed, _ := url.Parse(source.url)
			directPanel := parsed.Query().Get("viewPanel") != "" || parsed.Query().Get("panelId") != ""
			matches, err := matchGrafanaQuestions(candidates, question, directPanel)
			return matches, source.attachment, err
		}
		if unresolved != nil {
			return nil, -1, unresolved
		}
	}
	return nil, -1, nil
}
