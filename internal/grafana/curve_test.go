package grafana

import (
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
)

func TestCurveAnalysisDistinguishesSameExtremaWithDifferentTimeProfiles(t *testing.T) {
	const start, end = 1767261600000, 1767261608000
	early := []vision.CurveSample{
		{TimeMS: start + 3500, Value: 40},
		{TimeMS: start + 100, Value: 100},
		{TimeMS: start + 1100, Value: 40},
		{TimeMS: start + 1500, Value: 100},
		{TimeMS: start + 7900, Value: 100},
		{TimeMS: end + 1, Value: 999},
	}
	late := append([]vision.CurveSample(nil), early...)
	late[1].TimeMS, late[2].TimeMS = start+1100, start+4100
	curve, earlyFact := analyzeCurve("策略功率", "kW", early, start, end)
	_, lateFact := analyzeCurve("有功功率", "kW", late, start, end)
	if len(curve.Samples) != 5 || curve.Samples[0].TimeMS != start+100 || curve.Samples[2].TimeMS != start+1500 {
		t.Fatalf("only points in the time window, in chronological order: %+v", curve.Samples)
	}
	if !strings.Contains(earlyFact, "1/100/100/100/100/100 | 2/40/100/40/100/70 | -") ||
		!strings.Contains(earlyFact, "相邻样点最大变化 -60（距分段起点 100→1100 ms）") ||
		!strings.Contains(lateFact, "段宽 1000 ms") || strings.Contains(lateFact, "2/40/100/40/100/70") {
		t.Fatalf("expected differing mid-curve behavior, early %s, late %s", earlyFact, lateFact)
	}
}
