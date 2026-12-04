package rag

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func buildCurveObservationBlock(observations []Observation, includePoints bool) string {
	const maxSummaryBytes, maxPointBytes = 24_000, 24_000
	var summary, points strings.Builder
	var omitted int
	for _, observation := range observations {
		evidence := observation.Evidence
		if evidence == nil {
			continue
		}
		label := firstNonEmpty(observation.Label, "证据")
		for _, fact := range evidence.CurveFacts {
			line := fmt.Sprintf("\n[%s] %s", label, fact)
			if len(line)+summary.Len() > maxSummaryBytes {
				omitted++
				continue
			}
			summary.WriteString(line)
		}
		if !includePoints {
			continue
		}
		for _, curve := range evidence.Curves {
			if len(curve.Samples) == 0 || len(curve.Samples) > (maxPointBytes-points.Len())/4 {
				continue
			}
			start := curve.Samples[0].TimeMS
			var line strings.Builder
			fmt.Fprintf(&line, "\n[%s] %s (%s), 起点 %s, 共 %d 点：", label, curve.Name, curve.Unit, time.UnixMilli(start).UTC().Format(time.RFC3339Nano), len(curve.Samples))
			for i, sample := range curve.Samples {
				if i > 0 {
					line.WriteByte(' ')
				}
				fmt.Fprintf(&line, "%d=%s", sample.TimeMS-start, strconv.FormatFloat(sample.Value, 'g', -1, 64))
				if points.Len()+line.Len() > maxPointBytes {
					break
				}
			}
			// An incomplete curve can misrepresent when an anomaly ended, so
			// keep the full-window analysis when the point sequence will not fit.
			if points.Len()+line.Len() <= maxPointBytes {
				points.WriteString(line.String())
			}
		}
	}
	if summary.Len() == 0 && points.Len() == 0 {
		return ""
	}

	heading := "\n\n本次 Grafana 曲线分析（按时间顺序整理查询窗口内的时序点）："
	if !includePoints {
		heading = "\n\n早前 Grafana 曲线的全时段分段分析："
	}
	block := heading + "\n优先用时序分析趋势、跳变、持续偏差和信号先后。分段统计使用每段的所有有效样点，同一时间窗的分段边界相同；`-` 表示这一段无有效样点。不同序列只比较范围、设备层级和单位一致的数据；相同时间戳可逐点比较，分段均值只能用于判断区间趋势。缺测不当作零；采样间隔内的发生时间和持续时间只能估计；不能把同步变化直接视为因果。数据源查询可能已降采样。" + summary.String()
	if omitted > 0 {
		block += fmt.Sprintf("\n还有 %d 条曲线的分段信息超出分析上下文，不能据此判断这些曲线。", omitted)
	}
	if points.Len() > 0 {
		block += "\n以下序列给出查询返回的全部有效点，格式为距该行起点的毫秒数=值（时间基准 UTC）。其他序列使用全时段分段统计。" + points.String()
	}
	return block
}
