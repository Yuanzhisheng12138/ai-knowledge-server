// Package eval 提供检索评估指标（Recall@K / MRR / nDCG@K）。
package eval

import "math"

// dedupe 保持顺序去重，避免同一文档/片段出现多次影响排名指标。
func dedupe(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func relevantSet(expected []string) map[string]struct{} {
	set := make(map[string]struct{}, len(expected))
	for _, id := range expected {
		if id != "" {
			set[id] = struct{}{}
		}
	}
	return set
}

// RecallAtK 返回前 K 个结果中命中的期望条目占期望总数的比例。
// 期望为空时返回 0，调用方应跳过该样本。
func RecallAtK(expected, retrieved []string, k int) float64 {
	expected = dedupe(expected)
	if len(expected) == 0 || k <= 0 {
		return 0
	}
	relevant := relevantSet(expected)

	hits := 0
	for i, id := range dedupe(retrieved) {
		if i >= k {
			break
		}
		if _, ok := relevant[id]; ok {
			hits++
		}
	}
	return float64(hits) / float64(len(expected))
}

// ReciprocalRank 返回第一个命中结果的倒数排名；未命中返回 0。
func ReciprocalRank(expected, retrieved []string) float64 {
	relevant := relevantSet(expected)
	if len(relevant) == 0 {
		return 0
	}
	for i, id := range dedupe(retrieved) {
		if _, ok := relevant[id]; ok {
			return 1.0 / float64(i+1)
		}
	}
	return 0
}

// NDCGAtK 计算二值相关性（命中为 1）的归一化折损累计增益。
func NDCGAtK(expected, retrieved []string, k int) float64 {
	expected = dedupe(expected)
	if len(expected) == 0 || k <= 0 {
		return 0
	}
	relevant := relevantSet(expected)

	var dcg float64
	for i, id := range dedupe(retrieved) {
		if i >= k {
			break
		}
		if _, ok := relevant[id]; ok {
			dcg += 1.0 / math.Log2(float64(i)+2)
		}
	}

	ideal := len(expected)
	if ideal > k {
		ideal = k
	}
	var idcg float64
	for i := 0; i < ideal; i++ {
		idcg += 1.0 / math.Log2(float64(i)+2)
	}
	if idcg == 0 {
		return 0
	}
	return dcg / idcg
}
