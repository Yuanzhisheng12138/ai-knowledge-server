package rag

import (
	"strings"
	"unicode/utf8"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chunk"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
)

// 结构化切分（规划文档 4 「结构化切分 / 父子文档切分」的轻量版）：
//
//   - 跨 block 累积：连续短段落合并成一个块，直到接近 token 预算才落块；
//   - 标题面包屑：heading block 更新标题路径，每个块正文前写入
//     「一级 > 二级」形式的面包屑，避免标题与正文被切开后丢失上下文；
//   - 不跨页合并：页码变化先落块，保证 citations 页码准确；
//   - 表格原子性：表格单独成块，不从中间切分；
//   - 重叠只发生在同一标题段落内部的切分中。
//
// page 沿用上游语义：0 表示无页码信息，写入数据库后由 SQL 转成 NULL。

// headingNode 是标题路径上的一级。
type headingNode struct {
	Level int
	Text  string
}

// chunkPlanner 按文档顺序累积 block 并生成切分结果。
type chunkPlanner struct {
	cfg  ChunkingConfig
	path []headingNode

	buf    []string
	page   int
	hasBuf bool

	out []plannedChunk
}

// buildPlannedChunks 把 parser 的结构化 block 转换为待向量化的块。
func buildPlannedChunks(parsed *document.ParseResult, cfg ChunkingConfig) []plannedChunk {
	p := &chunkPlanner{cfg: cfg}
	for _, block := range parsed.Blocks {
		switch block.Type {
		case "heading":
			p.addHeading(block.Level, strings.TrimSpace(block.Text))
		case "table":
			// CSV 分行切分；其他格式维持现有表格行为。
			if block.Meta["header_row"] == true && block.Table != nil && len(block.Table.Rows) > 0 {
				p.addCSV(block)
			} else {
				p.addAtomic(blockText(block), block.Page)
			}
		default:
			p.addText(blockText(block), block.Page)
		}
	}
	p.flush()
	// 只有标题、没有正文的文档也不至于完全无块可用。
	if len(p.out) == 0 {
		if breadcrumb := strings.TrimSpace(p.withBreadcrumb("")); breadcrumb != "" {
			p.out = append(p.out, plannedChunk{Text: breadcrumb})
		}
	}
	return p.out
}

func (p *chunkPlanner) addHeading(level int, text string) {
	if text == "" {
		return
	}
	// 标题必须落块，否则面包屑会回溯应用到已累积的正文上。
	p.flush()
	if level <= 0 {
		level = 1
	}
	if level > 6 {
		level = 6
	}
	// level 2 会重置 level 2 及以下，避免出现 h1 > h2 > h3 > h2 这类错误路径。
	kept := p.path[:0]
	for _, node := range p.path {
		if node.Level < level {
			kept = append(kept, node)
		}
	}
	p.path = append(kept, headingNode{Level: level, Text: text})
}

func (p *chunkPlanner) addText(text string, page int) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}

	if p.hasBuf && page != p.page {
		p.flush()
	}

	if !p.hasBuf {
		if p.fits(text) {
			p.buf = []string{text}
			p.page = page
			p.hasBuf = true
			return
		}
		// 单个 block 已超预算：仅在该标题段落内部切分。
		for _, part := range p.splitBody(text) {
			p.emit(part, page)
		}
		return
	}

	if p.fits(strings.Join(append(p.buf, text), "\n")) {
		p.buf = append(p.buf, text)
		return
	}

	p.flush()
	p.addText(text, page)
}

// addAtomic 把内容作为独立块写出，不合并也不切分（用于表格）。
func (p *chunkPlanner) addAtomic(text string, page int) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	p.flush()
	p.emit(text, page)
}

func (p *chunkPlanner) flush() {
	if !p.hasBuf {
		return
	}
	p.emit(strings.Join(p.buf, "\n"), p.page)
	p.buf = nil
	p.hasBuf = false
	p.page = 0
}

func (p *chunkPlanner) emit(body string, page int) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	p.out = append(p.out, plannedChunk{Text: p.withBreadcrumb(body), Page: page})
}

// withBreadcrumb 在正文前加上当前标题路径，如「手册 > 故障码 E002」，空行后接正文。
func (p *chunkPlanner) withBreadcrumb(body string) string {
	if len(p.path) == 0 {
		return body
	}
	titles := make([]string, 0, len(p.path))
	for _, node := range p.path {
		titles = append(titles, node.Text)
	}
	return strings.Join(titles, " > ") + "\n\n" + body
}

// fits 判断正文加上面包屑后是否仍在预算内。
func (p *chunkPlanner) fits(body string) bool {
	full := p.withBreadcrumb(body)
	if p.cfg.Runes.MaxRunes > 0 {
		return utf8.RuneCountInString(full) <= p.cfg.Runes.MaxRunes
	}
	return chunk.EstimateTokens(full) <= p.tokenBudget()
}

// splitBody 在标题段落内部按预算切分正文（面包屑另行添加）。
func (p *chunkPlanner) splitBody(text string) []string {
	if p.cfg.Runes.MaxRunes > 0 {
		cfg := p.cfg.Runes
		cfg.MaxRunes = p.cfg.Runes.MaxRunes - utf8.RuneCountInString(p.breadcrumb()) - 2
		if cfg.MaxRunes < 64 {
			cfg.MaxRunes = 64
		}
		return chunkTexts(chunk.Split(text, cfg))
	}

	// 预留面包屑占用的 token，避免最终块超预算。
	size := p.tokenBudget() - chunk.EstimateTokens(p.breadcrumb())
	if size < 32 {
		size = 32
	}
	overlap := p.cfg.Tokens.Overlap
	if overlap < 0 {
		overlap = 0
	}
	return chunkTexts(chunk.SplitByTokens(text, chunk.TokenConfig{Size: size, Overlap: overlap}))
}

func (p *chunkPlanner) breadcrumb() string {
	if len(p.path) == 0 {
		return ""
	}
	return p.withBreadcrumb("")
}

func (p *chunkPlanner) tokenBudget() int {
	if p.cfg.Tokens.Size > 0 {
		return p.cfg.Tokens.Size
	}
	return 512
}

func chunkTexts(chunks []chunk.Chunk) []string {
	out := make([]string, 0, len(chunks))
	for _, c := range chunks {
		if text := strings.TrimSpace(c.Text); text != "" {
			out = append(out, text)
		}
	}
	return out
}

// addCSV repeats headers and identifiers while preserving complete rows and model boundaries.
func (p *chunkPlanner) addCSV(block document.Block) {
	p.flush()
	rows := block.Table.Rows
	header := rows[0]
	columns := map[string]int{}
	for index, name := range header {
		columns[strings.ToLower(strings.TrimSpace(name))] = index
	}
	prefix := strings.Join(header, " | ")
	body, group := "", ""
	for _, row := range rows[1:] {
		identifiers := []string{}
		for _, key := range []string{"device_type_code", "device_type", "device_type_name", "event_level"} {
			if index, ok := columns[key]; ok && index < len(row) {
				identifiers = append(identifiers, key+"="+strings.TrimSpace(row[index])+";")
			}
		}
		nextGroup := strings.Join(identifiers, " ")
		line := strings.Join(row, " | ")
		if body != "" && (group != nextGroup || !p.fits(group+"\n"+prefix+"\n"+body+"\n"+line)) {
			p.emit(group+"\n"+prefix+"\n"+body, block.Page)
			body = ""
		}
		group = nextGroup
		if body != "" {
			body += "\n"
		}
		body += line
	}
	if body != "" {
		p.emit(group+"\n"+prefix+"\n"+body, block.Page)
	}
}
