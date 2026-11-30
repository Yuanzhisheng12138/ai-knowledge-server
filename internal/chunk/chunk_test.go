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
