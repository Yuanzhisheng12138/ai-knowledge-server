package chunk

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSplitEmpty(t *testing.T) {
	if got := Split("   \n\n  ", Config{MaxRunes: 100}); len(got) != 0 {
		t.Fatalf("expected no chunks, got %d", len(got))
	}
}

func TestSplitChineseRespectsMaxRunes(t *testing.T) {
	text := strings.Repeat("这是第一句话。", 50)
	cfg := Config{MaxRunes: 100, OverlapRunes: 10, MinRunes: 20}

	chunks := Split(text, cfg)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if c.Index != i {
			t.Fatalf("chunk %d has index %d", i, c.Index)
		}
		if n := utf8.RuneCountInString(c.Text); n > cfg.MaxRunes {
			t.Fatalf("chunk %d has %d runes, max %d", i, n, cfg.MaxRunes)
		}
		if strings.TrimSpace(c.Text) == "" {
			t.Fatalf("chunk %d is empty", i)
		}
	}
}

func TestSplitPreservesContentWithoutOverlap(t *testing.T) {
	text := "第一段内容。第二句话也很重要！第三句继续说明？\n\n新的一段开始，包含更多中文文本。"
	chunks := Split(text, Config{MaxRunes: 20, OverlapRunes: 0, MinRunes: 5})
	if len(chunks) == 0 {
		t.Fatal("expected chunks")
	}

	var joined strings.Builder
	for _, c := range chunks {
		joined.WriteString(c.Text)
	}

	strip := func(s string) string {
		return strings.Join(strings.Fields(s), "")
	}
	if got, want := strip(joined.String()), strip(text); got != want {
		t.Fatalf("content mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestSplitLongTextWithoutPunctuation(t *testing.T) {
	text := strings.Repeat("知识", 300) // 600 runes
	cfg := Config{MaxRunes: 100, OverlapRunes: 0, MinRunes: 10}

	chunks := Split(text, cfg)
	if len(chunks) != 6 {
		t.Fatalf("expected 6 chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c.Text); n != 100 {
			t.Fatalf("chunk %d has %d runes, want 100", i, n)
		}
	}
}

func TestSplitOverlapPresent(t *testing.T) {
	text := strings.Repeat("句子内容需要足够长。", 20)
	cfg := Config{MaxRunes: 60, OverlapRunes: 12, MinRunes: 10}

	chunks := Split(text, cfg)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	// 相邻块应存在重叠：后一块包含前一块的末尾字符。
	prevTail := lastRunes(chunks[0].Text, 6)
	if !strings.Contains(chunks[1].Text, prevTail) {
		t.Fatalf("expected overlap %q in second chunk %q", prevTail, chunks[1].Text)
	}
}

func TestSplitMergesShortTail(t *testing.T) {
	text := "一个完整的段落内容。短尾。"
	cfg := Config{MaxRunes: 30, OverlapRunes: 0, MinRunes: 10}

	chunks := Split(text, cfg)
	if len(chunks) == 0 {
		t.Fatal("expected chunks")
	}
	last := chunks[len(chunks)-1]
	if utf8.RuneCountInString(last.Text) < cfg.MinRunes && len(chunks) > 1 {
		t.Fatalf("last chunk too short: %q", last.Text)
	}
}

func TestSplitEnglish(t *testing.T) {
	text := strings.Repeat("This is a sentence for testing. ", 10)
	chunks := Split(text, Config{MaxRunes: 100, OverlapRunes: 20, MinRunes: 20})
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c.Text); n > 100 {
			t.Fatalf("chunk %d too long: %d", i, n)
		}
	}
}

func lastRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[len(runes)-n:])
}

func TestEstimateTokens(t *testing.T) {
	tests := []struct {
		name string
		text string
		want int
	}{
		{name: "empty", text: "", want: 0},
		{name: "two chinese chars", text: "你好", want: 2},
		{name: "four latin chars", text: "abcd", want: 1},
		{name: "five latin chars ceil", text: "abcde", want: 2},
		{name: "mixed", text: "你好世界abcd", want: 5},
		{name: "punctuation counted", text: "a,b", want: 1},
		{name: "japanese kana", text: "こんにちは", want: 5},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimateTokens(tc.text); got != tc.want {
				t.Fatalf("EstimateTokens(%q) = %d, want %d", tc.text, got, tc.want)
			}
		})
	}
}

func TestRunesForTokens(t *testing.T) {
	chinese := strings.Repeat("知识库检索", 100)                // 纯中文
	english := strings.Repeat("knowledge retrieval ", 100) // 纯英文
	mixed := strings.Repeat("知识库 retrieval 检索 ", 50)

	tests := []struct {
		name    string
		tokens  int
		text    string
		wantMin int
		wantMax int
	}{
		{name: "chinese about 1 rune per token", tokens: 100, text: chinese, wantMin: 100, wantMax: 140},
		{name: "english about 4 runes per token", tokens: 100, text: english, wantMin: 350, wantMax: 400},
		{name: "mixed between", tokens: 100, text: mixed, wantMin: 100, wantMax: 400},
		{name: "empty text falls back", tokens: 100, text: "", wantMin: 100, wantMax: 100},
		{name: "zero tokens", tokens: 0, text: chinese, wantMin: 0, wantMax: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RunesForTokens(tc.tokens, tc.text)
			if got < tc.wantMin || got > tc.wantMax {
				t.Fatalf("RunesForTokens(%d, %q...) = %d, want in [%d, %d]", tc.tokens, tc.name, got, tc.wantMin, tc.wantMax)
			}
		})
	}
}

func TestSplitByTokensRespectsBudget(t *testing.T) {
	text := strings.Repeat("逆变器过温需要检查风扇。", 200)
	chunks := SplitByTokens(text, TokenConfig{Size: 128, Overlap: 16})
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	// 中文约 1 rune/token，128 tokens 对应的 rune 预算不应远超 128*4。
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c.Text); n > 128*4 {
			t.Fatalf("chunk %d has %d runes, exceeds 4x token budget", i, n)
		}
	}
}

func TestSplitByTokensDefaults(t *testing.T) {
	text := strings.Repeat("知识库。", 50)
	chunks := SplitByTokens(text, TokenConfig{})
	if len(chunks) == 0 {
		t.Fatal("expected chunks with default token config")
	}
}
