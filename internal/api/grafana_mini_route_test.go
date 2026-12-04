package api

import (
	"context"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
)

type miniRouterFixture struct {
	llm.Client
	answer string
	prompt string
}

func (m *miniRouterFixture) Configured() bool { return true }
func (m *miniRouterFixture) Chat(_ context.Context, messages []llm.Message) (string, error) {
	m.prompt = messages[len(messages)-1].Content
	return m.answer, nil
}

func TestSelectMiniDashboardSemanticRoute(t *testing.T) {
	candidates := []miniDashboardCandidate{
		{configured: model.KnowledgeBaseGrafanaMiniDashboard{Name: "温控", Keywords: []string{"过温"}}, link: "private-device-link"},
		{configured: model.KnowledgeBaseGrafanaMiniDashboard{Name: "停机", Keywords: []string{"脱网"}, Panels: []model.GrafanaMiniPanel{{Title: "状态"}, {Title: "功率"}}}, link: "private-device-link"},
	}
	model := &miniRouterFixture{answer: "2"}
	s := &Server{Deps: Deps{GrafanaRouter: model}}
	target, err := s.selectMiniDashboard(context.Background(), candidates, "为什么没有输出？")
	if err != nil || target.configured.Name != "停机" || len(target.configured.Panels) != 2 {
		t.Fatalf("wrong mini Dashboard selected: %v, %v", target.configured.Name, err)
	}
	if strings.Contains(model.prompt, "private-device-link") || !strings.Contains(model.prompt, "功率") {
		t.Fatalf("router should use group metadata without device links: %s", model.prompt)
	}
	model.answer = "999"
	if _, err := s.selectMiniDashboard(context.Background(), candidates, "查设备"); err == nil {
		t.Fatal("out-of-range model output must not execute a group")
	}
	if target, err := s.selectMiniDashboard(context.Background(), candidates, "设备脱网了"); err != nil || target.configured.Name != "停机" {
		t.Fatalf("unique keyword should work when model is unavailable: %v, %v", target.configured.Name, err)
	}
}
