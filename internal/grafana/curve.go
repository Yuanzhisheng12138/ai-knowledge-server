package grafana

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
)

// Fixed time buckets let the model compare busy curves across panels without
// assigning the same timestamp to samples reported at different times.
func analyzeCurve(name, unit string, samples []vision.CurveSample, from, to int64) (vision.Curve, string) {
	samples = slices.DeleteFunc(samples, func(sample vision.CurveSample) bool {
		return sample.TimeMS < from || sample.TimeMS > to
	})
	if len(samples) == 0 {
		return vision.Curve{}, ""
	}
	slices.SortStableFunc(samples, func(a, b vision.CurveSample) int {
		switch {
		case a.TimeMS < b.TimeMS:
			return -1
		case a.TimeMS > b.TimeMS:
			return 1
		default:
			return 0
		}
	})
	type bucket struct {
		count                       int
		first, last, min, max, mean float64
	}
	var buckets [8]bucket
	span := max(int64(1), (to-from+int64(len(buckets))-1)/int64(len(buckets)))
	var largestJump float64
	var jumpBefore, jumpAfter, gapBefore, gapAfter int64
	for i, sample := range samples {
		index := min(int((sample.TimeMS-from)/span), len(buckets)-1)
		part := &buckets[index]
		if part.count == 0 {
			part.first, part.min, part.max = sample.Value, sample.Value, sample.Value
		}
		part.count++
		part.last = sample.Value
		part.min, part.max = min(part.min, sample.Value), max(part.max, sample.Value)
		part.mean += (sample.Value - part.mean) / float64(part.count)
		if i > 0 {
			prev := samples[i-1]
			if change := sample.Value - prev.Value; math.Abs(change) > math.Abs(largestJump) && sample.TimeMS > prev.TimeMS {
				largestJump, jumpBefore, jumpAfter = change, prev.TimeMS, sample.TimeMS
			}
			if sample.TimeMS-prev.TimeMS > gapAfter-gapBefore {
				gapBefore, gapAfter = prev.TimeMS, sample.TimeMS
			}
		}
	}

	var fact strings.Builder
	fmt.Fprintf(&fact, "%s（%d 点", name, len(samples))
	if unit != "" {
		fmt.Fprintf(&fact, "，%s", unit)
	}
	fmt.Fprintf(&fact, "），分段起点 %s，段宽 %d ms，依时间顺序列出点数/首值/末值/最小/最大/点均值：", time.UnixMilli(from).UTC().Format(time.RFC3339Nano), span)
	for i, part := range buckets {
		if i > 0 {
			fact.WriteString(" | ")
		}
		if part.count == 0 {
			fact.WriteByte('-')
			continue
		}
		fmt.Fprintf(&fact, "%d/%s/%s/%s/%s/%s", part.count, formatNumber(part.first), formatNumber(part.last), formatNumber(part.min), formatNumber(part.max), formatNumber(part.mean))
	}
	if largestJump != 0 {
		fmt.Fprintf(&fact, "；相邻样点最大变化 %s（距分段起点 %d→%d ms）", formatNumber(largestJump), jumpBefore-from, jumpAfter-from)
	}
	if gapAfter > gapBefore {
		fmt.Fprintf(&fact, "；相邻样点最大间隔 %d ms（起点后 %d ms）", gapAfter-gapBefore, gapBefore-from)
	}
	return vision.Curve{Name: name, Unit: unit, Samples: samples}, fact.String()
}
