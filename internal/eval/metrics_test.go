package eval

import (
	"math"
	"testing"
)

func approxEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestRecallAtK(t *testing.T) {
	expected := []string{"d1", "d2"}
	tests := []struct {
		name      string
		retrieved []string
		k         int
		want      float64
	}{
		{name: "both in top2", retrieved: []string{"d1", "d2", "d3"}, k: 2, want: 1},
		{name: "one in top1", retrieved: []string{"d1", "d3"}, k: 1, want: 0.5},
		{name: "outside k", retrieved: []string{"d3", "d4", "d1"}, k: 2, want: 0},
		{name: "duplicates deduped", retrieved: []string{"d1", "d1", "d2"}, k: 2, want: 1},
		{name: "empty expected", retrieved: []string{"d1"}, k: 5, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			exp := expected
			if tc.name == "empty expected" {
				exp = nil
			}
			if got := RecallAtK(exp, tc.retrieved, tc.k); !approxEqual(got, tc.want) {
				t.Fatalf("RecallAtK = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReciprocalRank(t *testing.T) {
	expected := []string{"d2"}
	if got := ReciprocalRank(expected, []string{"d1", "d2"}); !approxEqual(got, 0.5) {
		t.Fatalf("MRR = %v, want 0.5", got)
	}
	if got := ReciprocalRank(expected, []string{"d1", "d3"}); got != 0 {
		t.Fatalf("MRR = %v, want 0", got)
	}
	if got := ReciprocalRank(expected, []string{"d2", "d1"}); !approxEqual(got, 1) {
		t.Fatalf("MRR = %v, want 1", got)
	}
}

func TestNDCGAtK(t *testing.T) {
	// 命中排第 1 且只有一个期望：nDCG = 1。
	if got := NDCGAtK([]string{"d1"}, []string{"d1"}, 10); !approxEqual(got, 1) {
		t.Fatalf("nDCG = %v, want 1", got)
	}
	// 命中排第 2 且只有一个期望：dcg = 1/log2(3)。
	want := (1 / math.Log2(3))
	if got := NDCGAtK([]string{"d1"}, []string{"d9", "d1"}, 10); !approxEqual(got, want) {
		t.Fatalf("nDCG = %v, want %v", got, want)
	}
	// 期望两个，只命中一个且排第 1：dcg=1, idcg=1+1/log2(3)。
	idcg := 1 + 1/math.Log2(3)
	if got := NDCGAtK([]string{"d1", "d2"}, []string{"d1"}, 10); !approxEqual(got, 1/idcg) {
		t.Fatalf("nDCG = %v, want %v", got, 1/idcg)
	}
	if got := NDCGAtK(nil, []string{"d1"}, 10); got != 0 {
		t.Fatalf("nDCG = %v, want 0", got)
	}
}
