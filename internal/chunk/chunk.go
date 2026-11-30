// Package chunk 实现支持中英文的递归文本切分。
//
// 切分策略：优先按段落、换行、句末标点拆分，最后按字符上限硬切；
// 超过上限的片段会被合并成不超过 MaxRunes 的块，并在相邻块之间保留少量重叠。
package chunk

import (
	"strings"
	"unicode/utf8"
)

// Config 控制切分行为。
type Config struct {
	// MaxRunes 是单个块的最大字符数（按 rune 计，对中文友好）。
	MaxRunes int
	// OverlapRunes 是相邻块之间保留的重叠字符数。
	OverlapRunes int
	// MinRunes 用于合并过短的尾部块。
	MinRunes int
}

// Chunk 是一个切分结果。
type Chunk struct {
	Index int
	Text  string
}

// separators 按优先级从高到低排列。
var separators = []string{
	"\n\n",
	"\n",
	"。",
	"！",
	"？",
	"；",
	"…",
	"! ",
	"? ",
	"; ",
	". ",
	"，",
	", ",
}

// Split 把文本切分为若干块。
func Split(text string, cfg Config) []Chunk {
	cfg = cfg.normalized()
	text = normalize(text)
	if text == "" {
		return nil
	}

	pieces := splitRecursive(text, separators, cfg.MaxRunes)
	merged := merge(pieces, cfg)

	out := make([]Chunk, 0, len(merged))
	for _, text := range merged {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			continue
		}
		out = append(out, Chunk{Index: len(out), Text: trimmed})
	}
	return out
}

func (c Config) normalized() Config {
	if c.MaxRunes <= 0 {
		c.MaxRunes = 800
	}
	if c.OverlapRunes < 0 {
		c.OverlapRunes = 0
	}
	if c.OverlapRunes >= c.MaxRunes {
		c.OverlapRunes = c.MaxRunes / 4
	}
	if c.MinRunes <= 0 {
		c.MinRunes = c.MaxRunes / 10
	}
	if c.MinRunes >= c.MaxRunes {
		c.MinRunes = c.MaxRunes / 10
	}
	return c
}

func normalize(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	for strings.Contains(text, "\n\n\n") {
		text = strings.ReplaceAll(text, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(text)
}

// splitRecursive 依次尝试分隔符，直到每段都不超过 max。
func splitRecursive(text string, seps []string, max int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if utf8.RuneCountInString(text) <= max {
		return []string{text}
	}
	if len(seps) == 0 {
		return hardSplit(text, max)
	}

	sep := seps[0]
	parts := strings.SplitAfter(text, sep)

	var out []string
	for _, part := range parts {
		out = append(out, splitRecursive(part, seps[1:], max)...)
	}

	// 当前分隔符没有命中，换下一个优先级继续。
	if len(out) <= 1 {
		return splitRecursive(text, seps[1:], max)
	}
	return out
}

// hardSplit 按字符数硬切，用于没有任何标点的长文本。
func hardSplit(text string, max int) []string {
	runes := []rune(text)
	var out []string
	for len(runes) > max {
		out = append(out, string(runes[:max]))
		runes = runes[max:]
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}

func merge(pieces []string, cfg Config) []string {
	var chunks []string
	current := ""

	flush := func() {
		if strings.TrimSpace(current) != "" {
			chunks = append(chunks, current)
		}
		current = ""
	}

	for _, piece := range pieces {
		for _, p := range ensureMax(strings.TrimSpace(piece), cfg.MaxRunes) {
			if p == "" {
				continue
			}
			if current == "" {
				current = p
				continue
			}
			if runeLen(current)+1+runeLen(p) <= cfg.MaxRunes {
				current += "\n" + p
				continue
			}

			flush()

			overlap := tailRunes(chunks[len(chunks)-1], cfg.OverlapRunes)
			if overlap != "" && runeLen(overlap)+1+runeLen(p) <= cfg.MaxRunes {
				current = overlap + "\n" + p
			} else {
				current = p
			}
		}
	}
	flush()

	// 合并过短的尾块，避免产生无检索价值的碎片。
	if len(chunks) >= 2 && runeLen(chunks[len(chunks)-1]) < cfg.MinRunes {
		last := chunks[len(chunks)-1]
		prev := chunks[len(chunks)-2]
		if runeLen(prev)+1+runeLen(last) <= cfg.MaxRunes {
			chunks[len(chunks)-2] = prev + "\n" + last
			chunks = chunks[:len(chunks)-1]
		}
	}
	return chunks
}

func ensureMax(text string, max int) []string {
	if text == "" {
		return nil
	}
	if runeLen(text) <= max {
		return []string{text}
	}
	return hardSplit(text, max)
}

func runeLen(s string) int {
	return utf8.RuneCountInString(s)
}

func tailRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[len(runes)-n:])
}
