package rag

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
)

func TestBuildMessagesIncludesInteriorGrafanaPoints(t *testing.T) {
	const start = 1767261600000
	e := &vision.Evidence{
		ChartType:  "dashboard",
		Facts:      []string{"两条曲线最大值均为 90，末值均为 90。"},
		CurveFacts: []string{"中间分段有功功率曾低于策略功率。"},
		Curves: []vision.Curve{
			{Name: "策略功率", Unit: "kW", Samples: []vision.CurveSample{{TimeMS: start, Value: 90}, {TimeMS: start + 500, Value: 86.25}, {TimeMS: start + 3000, Value: 90}}},
			{Name: "有功功率", Unit: "kW", Samples: []vision.CurveSample{{TimeMS: start, Value: 90}, {TimeMS: start + 500, Value: 74.25}, {TimeMS: start + 3000, Value: 90}}},
		},
	}
	observations := []Observation{{Label: "PCS 功率", Evidence: e}}
	current := buildMessages(nil, "是否跟随策略？", nil, observations, nil)[0].Content
	for _, want := range []string{"[PCS 功率] 策略功率", "0=90 500=86.25 3000=90", "0=90 500=74.25 3000=90", "中间分段有功功率"} {
		if !strings.Contains(current, want) {
			t.Fatalf("missing curve evidence %q", want)
		}
	}
	if data, err := json.Marshal(e); err != nil || strings.Contains(string(data), "74.25") || !strings.Contains(string(data), "curve_facts") {
		t.Fatalf("only the time-window analysis should be persisted alongside the existing evidence: %s, %v", data, err)
	}
	history := buildMessages(nil, "为什么没有跟上？", nil, nil, observations)[0].Content
	if !strings.Contains(history, "中间分段有功功率") || strings.Contains(history, "500=74.25") {
		t.Fatal("follow-up should retain the saved time-window analysis")
	}
}

func TestLargeGrafanaCurvesKeepWholeWindowCoverage(t *testing.T) {
	samples := make([]vision.CurveSample, 8000)
	for i := range samples {
		samples[i] = vision.CurveSample{TimeMS: 1767261600000 + int64(i*5000), Value: float64(i)}
	}
	e := &vision.Evidence{
		CurveFacts: []string{"功率（8000 点），首段与末段均有覆盖。"},
		Curves:     []vision.Curve{{Name: "功率", Samples: samples}},
	}
	block := buildCurveObservationBlock([]Observation{{Evidence: e}}, true)
	if !strings.Contains(block, "功率（8000 点），首段与末段均有覆盖") || strings.Contains(block, "0=0 5000=1") {
		t.Fatalf("expected only whole-window analysis for a curve too large to include: %s", block)
	}
}
