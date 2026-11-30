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

// TokenConfig 是按 token 预算切分的配置（文档 12.7：512/64）。
type TokenConfig struct {
	Size    int
	Overlap int
}

const (
	defaultSizeTokens    = 512
	defaultOverlapTokens = 64
	// cjkRunesPerToken：中日韩字符约 1 字符 1 token。
	cjkRunesPerToken = 1.0
	// latinRunesPerToken：其余字符约 4 字符 1 token。
	latinRunesPerToken = 4.0
)

func (c TokenConfig) normalized() TokenConfig {
	if c.Size <= 0 {
		c.Size = defaultSizeTokens
	}
	if c.Overlap < 0 {
		c.Overlap = 0
	}
	if c.Overlap >= c.Size {
		c.Overlap = c.Size / 8
	}
	return c
}

// IsCJK 判断是否为中日韩字符。
func IsCJK(r rune) bool {
	switch {
	case r >= 0x4E00 && r <= 0x9FFF, // CJK 统一表意文字
		r >= 0x3400 && r <= 0x4DBF, // 扩展 A
		r >= 0xF900 && r <= 0xFAFF, // 兼容表意文字
		r >= 0x3040 && r <= 0x30FF, // 日文假名
		r >= 0xAC00 && r <= 0xD7AF: // 韩文音节
		return true
	}
	return false
}

// EstimateTokens 轻量估算 token 数：CJK 每字符约 1 token，其余每 4 字符约 1 token。
// 这是近似值，不依赖具体 tokenizer；用于切分预算与统计，不作为计费依据。
func EstimateTokens(text string) int {
	cjk := 0
	other := 0
	for _, r := range text {
		if IsCJK(r) {
			cjk++
		} else {
			other++
		}
	}
	// 非 CJK 部分向上取整，避免把少量字符算成 0 token。
	return cjk + (other+3)/4
}

// RunesForTokens 按给定文本的实测 token 密度，把 token 预算换算为 rune 预算。
//
// 纯中文约 1 rune/token，纯英文约 4 runes/token，混合文本介于两者之间；
// 结果被限制在 [tokens, 4*tokens] 区间，避免极端文本产生异常预算。
func RunesForTokens(tokens int, text string) int {
	if tokens <= 0 {
		return 0
	}
	runes := utf8.RuneCountInString(text)
	estimated := EstimateTokens(text)
	if runes == 0 || estimated == 0 {
		// 文本为空时按 CJK 保守估计（1 rune/token）。
		return tokens
	}

	budget := int(float64(tokens) * float64(runes) / float64(estimated))
	if budget < tokens {
		budget = tokens
	}
	if budget > tokens*int(latinRunesPerToken) {
		budget = tokens * int(latinRunesPerToken)
	}
	return budget
}

// SplitByTokens 按 token 预算切分：先把预算换算成该文本的 rune 预算，再复用 Split。
//
// 注意 512 tokens 并不等于 512 个汉字：中文约 1 token/字，英文约 4 字符/token，
// 因此同一 token 预算在不同语言下对应的字符数不同。
func SplitByTokens(text string, cfg TokenConfig) []Chunk {
	cfg = cfg.normalized()
	maxRunes := RunesForTokens(cfg.Size, text)
	overlapRunes := RunesForTokens(cfg.Overlap, text)
	return Split(text, Config{
		MaxRunes:     maxRunes,
		OverlapRunes: overlapRunes,
		MinRunes:     maxRunes / 10,
	})
}
