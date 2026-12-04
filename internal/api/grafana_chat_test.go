package api

import (
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
)

func TestMatchGrafanaQuestions(t *testing.T) {
	candidates := []grafanaCandidate{
		{target: grafana.MCPTarget{Alias: "PCS状态", URL: "/p1"}, keywords: []string{"停机", "PCS"}},
		{target: grafana.MCPTarget{Alias: "告警", URL: "/p2"}, keywords: []string{"停机"}},
		{target: grafana.MCPTarget{Alias: "功率", URL: "/p3"}, keywords: []string{"功率"}},
	}
	found, err := matchGrafanaQuestions(candidates, "这台 pcs 停机了吗？", false)
	if err != nil || len(found) != 2 || found[0].Alias != "PCS状态" || found[1].Alias != "告警" {
		t.Fatalf("failed to select two templates: %v, %v", found, err)
	}
	if _, err := matchGrafanaQuestions(candidates, "怎么看？", false); err == nil {
		t.Fatal("ambiguous request must not choose unrelated templates")
	}
	if matches, err := matchGrafanaQuestions(candidates[:1], "先看一下", true); err != nil || len(matches) != 1 {
		t.Fatalf("explicit panel link should still work: %v %v", matches, err)
	}
}
