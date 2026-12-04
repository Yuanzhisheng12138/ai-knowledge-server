package api

import (
	"context"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/google/uuid"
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
	model := &miniRouterFixture{answer: `{"scope":"检查运行状态和输出功率","selections":[{"dashboard":2,"panels":[2]}]}`}
	s := &Server{Deps: Deps{GrafanaRouter: model}}
	plan, err := s.selectMiniDashboard(context.Background(), candidates, "为什么没有输出？")
	if err != nil || plan.Scope == "" || len(plan.Selections) != 1 || plan.Selections[0].Dashboard != 2 ||
		len(plan.Selections[0].Panels) != 1 || plan.Selections[0].Panels[0] != 2 {
		t.Fatalf("wrong mini Dashboard panels selected: %+v, %v", plan, err)
	}
	if strings.Contains(model.prompt, "private-device-link") || !strings.Contains(model.prompt, "功率") {
		t.Fatalf("router should use group metadata without device links: %s", model.prompt)
	}
	model.answer = `{"scope":"范围","selections":[{"dashboard":2,"panels":[999]}]}`
	if _, err := s.selectMiniDashboard(context.Background(), candidates, "查设备"); err == nil {
		t.Fatal("out-of-range model output must not execute a panel")
	}
	if plan, err := s.selectMiniDashboard(context.Background(), candidates, "设备脱网了"); err != nil ||
		len(plan.Selections) != 1 || plan.Selections[0].Dashboard != 2 || len(plan.Selections[0].Panels) != 2 {
		t.Fatalf("unique keyword should use the full group when model output is invalid: %+v, %v", plan, err)
	}
	model.answer = `{"scope":"与温控模板无关","selections":[]}`
	if _, err := s.selectMiniDashboard(context.Background(), candidates, "设备没有过温"); err == nil {
		t.Fatal("an explicit no-match plan should not execute a keyword fallback")
	}
}

func TestResolveMiniDashboardSelectsAndDeduplicatesPanels(t *testing.T) {
	const dashboard = "https://grafana.example.com/d/pcs/ems?orgId=1"
	kb := uuid.New()
	panels, err := grafana.New(config.GrafanaConfig{}).WithAnonymousTransport(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Deps: Deps{
		GrafanaMCP:    (*grafana.MCPClient)(nil).WithAnonymousClient(panels),
		GrafanaRouter: &miniRouterFixture{answer: `{"scope":"排查功率下降前后的状态和温度","selections":[{"dashboard":1,"panels":[1,2]},{"dashboard":2,"panels":[1,2]}]}`},
	}}
	rows := []model.KnowledgeBaseGrafanaMiniDashboard{
		{KnowledgeBaseID: kb, DashboardURL: dashboard, Name: "PCS 出力", Keywords: []string{"功率"},
			Panels: []model.GrafanaMiniPanel{{ID: 242, Title: "功率"}, {ID: 4, Title: "状态"}, {ID: 7, Title: "电流"}}},
		{KnowledgeBaseID: kb, DashboardURL: dashboard, Name: "温控", Keywords: []string{"温度"},
			Panels: []model.GrafanaMiniPanel{{ID: 4, Title: "状态"}, {ID: 5, Title: "温度"}}},
	}
	targets, found, err := s.resolveMiniDashboard(context.Background(), rows, dashboard+"&var-deviceId=pcs-8&from=now-3h", "突然降功率，温度也升高了")
	if err != nil || !found || len(targets) != 3 {
		t.Fatalf("expected three deduplicated panels: %+v, %t, %v", targets, found, err)
	}
	if targets[0].TroubleshootingScope == "" || !strings.Contains(targets[2].URL, "viewPanel=5") {
		t.Fatalf("expected scope and selected temperature panel: %+v", targets)
	}
	for _, target := range targets {
		if strings.Contains(target.URL, "viewPanel=7") || !strings.Contains(target.URL, "var-deviceId=pcs-8") {
			t.Fatalf("incorrect selected target: %+v", target)
		}
	}
}

func TestRegionalMiniPanelMatchesIdentity(t *testing.T) {
	saved := model.GrafanaMiniPanel{ID: 242, Title: "PCS 功率"}
	catalogue := []grafana.PanelOption{
		{ID: 242, Title: "另一个指标", Selectable: true},
		{ID: 300, Title: "PCS 功率", Selectable: true},
	}
	if actual := regionalMiniPanelID(saved, catalogue); actual != 300 {
		t.Fatalf("expected unique matching title, got %d", actual)
	}
	catalogue = append(catalogue, grafana.PanelOption{ID: 401, Title: "PCS 功率", Selectable: true})
	if actual := regionalMiniPanelID(saved, catalogue); actual != 0 {
		t.Fatalf("ambiguous title matched panel %d", actual)
	}
}
