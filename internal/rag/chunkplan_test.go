package rag

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chunk"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
)

func textBlock(text string, page int) document.Block {
	return document.Block{Type: "paragraph", Text: text, Page: page}
}

func headingBlock(level int, text string, page int) document.Block {
	return document.Block{Type: "heading", Level: level, Text: text, Page: page}
}

func tableBlock(rows [][]string, page int) document.Block {
	return document.Block{Type: "table", Page: page, Table: &document.Table{Rows: rows}}
}

func plan(blocks []document.Block, cfg ChunkingConfig) []plannedChunk {
	return buildPlannedChunks(&document.ParseResult{Blocks: blocks}, cfg)
}

func defaultTokenConfig(size, overlap int) ChunkingConfig {
	return ChunkingConfig{Tokens: chunk.TokenConfig{Size: size, Overlap: overlap}}
}

func TestStructuralChunkHeadingAndParagraphMerge(t *testing.T) {
	blocks := []document.Block{
		headingBlock(1, "储能设备故障码手册", 1),
		headingBlock(2, "故障码 E002", 1),
		textBlock("逆变器过温。确认散热风扇运行正常并清理散热片，避免长期高温降额。", 1),
	}

	chunks := plan(blocks, defaultTokenConfig(512, 64))
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1 (heading and body should share one chunk)", len(chunks))
	}

	got := chunks[0].Text
	wantPrefix := "储能设备故障码手册 > 故障码 E002\n\n"
	if !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("chunk does not start with breadcrumb %q: %q", wantPrefix, got)
	}
	if !strings.Contains(got, "逆变器过温。") {
		t.Fatalf("chunk lost body text: %q", got)
	}
	if chunks[0].Page != 1 {
		t.Fatalf("page = %d, want 1", chunks[0].Page)
	}
}

func TestStructuralChunkMergesConsecutiveShortBlocks(t *testing.T) {
	blocks := []document.Block{
		textBlock("第一段很短。", 0),
		textBlock("第二段也很短。", 0),
		textBlock("第三段同样短。", 0),
	}

	chunks := plan(blocks, defaultTokenConfig(512, 64))
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1 (short blocks should merge)", len(chunks))
	}
	for _, want := range []string{"第一段很短。", "第二段也很短。", "第三段同样短。"} {
		if !strings.Contains(chunks[0].Text, want) {
			t.Fatalf("merged chunk missing %q: %q", want, chunks[0].Text)
		}
	}
}

func TestStructuralChunkLongSectionKeepsBreadcrumb(t *testing.T) {
	blocks := []document.Block{headingBlock(1, "手册名称", 1)}
	for i := 0; i < 40; i++ {
		blocks = append(blocks, textBlock(fmt.Sprintf("第%d段：逆变器过温需要检查散热风扇与通风环境，避免长期高温降额运行。", i), 1))
	}

	chunks := plan(blocks, defaultTokenConfig(120, 16))
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d, want multiple chunks for a long section", len(chunks))
	}
	for i, c := range chunks {
		if !strings.HasPrefix(c.Text, "手册名称\n\n") {
			t.Fatalf("chunk %d missing breadcrumb prefix: %q", i, c.Text)
		}
	}
}

func TestStructuralChunkDoesNotMergeAcrossPages(t *testing.T) {
	blocks := []document.Block{
		headingBlock(1, "手册", 1),
		textBlock("第一页的正文内容。", 1),
		textBlock("第二页的正文内容。", 2),
	}

	chunks := plan(blocks, defaultTokenConfig(2048, 64))
	if len(chunks) != 2 {
		t.Fatalf("chunks = %d, want 2 (page change must flush)", len(chunks))
	}
	if chunks[0].Page != 1 || chunks[1].Page != 2 {
		t.Fatalf("pages = %d,%d, want 1,2", chunks[0].Page, chunks[1].Page)
	}
	if !strings.Contains(chunks[0].Text, "第一页") || !strings.Contains(chunks[1].Text, "第二页") {
		t.Fatalf("page contents split incorrectly: %q / %q", chunks[0].Text, chunks[1].Text)
	}
}

func TestStructuralChunkKeepsUnknownPageAsZero(t *testing.T) {
	chunks := plan([]document.Block{textBlock("无页码的 Markdown 段落。", 0)}, defaultTokenConfig(512, 64))
	if len(chunks) != 1 || chunks[0].Page != 0 {
		t.Fatalf("page = %d, want 0 (normalized to NULL later)", chunks[0].Page)
	}
}

func TestStructuralChunkTableIsAtomic(t *testing.T) {
	rows := [][]string{{"故障码", "原因"}, {"E002", "逆变器过温"}}
	blocks := []document.Block{
		headingBlock(2, "故障码表", 1),
		textBlock("下表列出常见故障码。", 1),
		tableBlock(rows, 1),
		textBlock("表格后的补充说明。", 1),
	}

	chunks := plan(blocks, defaultTokenConfig(512, 64))
	if len(chunks) != 3 {
		t.Fatalf("chunks = %d, want 3 (paragraph, table, paragraph)", len(chunks))
	}

	tableChunk := chunks[1].Text
	if !strings.HasPrefix(tableChunk, "故障码表\n\n") {
		t.Fatalf("table chunk missing breadcrumb: %q", tableChunk)
	}
	if !strings.Contains(tableChunk, "故障码 | 原因") || !strings.Contains(tableChunk, "E002 | 逆变器过温") {
		t.Fatalf("table rows were split or lost: %q", tableChunk)
	}
	if strings.Contains(tableChunk, "下表列出常见故障码") || strings.Contains(tableChunk, "表格后的补充说明") {
		t.Fatalf("table chunk merged with surrounding paragraphs: %q", tableChunk)
	}
}

func TestStructuralChunkLongTableNotSplit(t *testing.T) {
	rows := make([][]string, 0, 200)
	for i := 0; i < 200; i++ {
		rows = append(rows, []string{fmt.Sprintf("CODE-%03d", i), "逆变器过温需要检查散热风扇并清理散热片"})
	}
	chunks := plan([]document.Block{tableBlock(rows, 3)}, defaultTokenConfig(32, 8))
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1 (table must stay atomic)", len(chunks))
	}
	if !strings.Contains(chunks[0].Text, "CODE-199") {
		t.Fatalf("long table lost its tail rows")
	}
	if chunks[0].Page != 3 {
		t.Fatalf("page = %d, want 3", chunks[0].Page)
	}
}

func TestStructuralChunkHeadingLevelRollback(t *testing.T) {
	blocks := []document.Block{
		headingBlock(1, "一级标题", 1),
		headingBlock(2, "二级 A", 1),
		headingBlock(3, "三级 A1", 1),
		headingBlock(2, "二级 B", 1),
		textBlock("二级 B 下的正文。", 1),
	}

	chunks := plan(blocks, defaultTokenConfig(512, 64))
	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1", len(chunks))
	}
	want := "一级标题 > 二级 B\n\n二级 B 下的正文。"
	if chunks[0].Text != want {
		t.Fatalf("breadcrumb = %q, want %q (h3 must be dropped)", chunks[0].Text, want)
	}
	if strings.Contains(chunks[0].Text, "三级 A1") {
		t.Fatalf("stale h3 leaked into breadcrumb: %q", chunks[0].Text)
	}
}

func TestStructuralChunkRuneOverride(t *testing.T) {
	cfg := ChunkingConfig{Runes: chunk.Config{MaxRunes: 120, OverlapRunes: 20}}
	blocks := []document.Block{headingBlock(1, "标题", 0)}
	for i := 0; i < 20; i++ {
		blocks = append(blocks, textBlock("这是一段用于测试 rune 预算覆盖的正文内容。", 0))
	}

	chunks := plan(blocks, cfg)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d, want multiple chunks with rune budget", len(chunks))
	}
	for i, c := range chunks {
		if !strings.HasPrefix(c.Text, "标题\n\n") {
			t.Fatalf("chunk %d missing breadcrumb: %q", i, c.Text)
		}
	}
}

func TestStructuralChunkHeadingOnlyDocument(t *testing.T) {
	chunks := plan([]document.Block{
		headingBlock(1, "储能设备故障码手册", 0),
		headingBlock(2, "故障码 E002", 0),
	}, defaultTokenConfig(512, 64))

	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1 breadcrumb-only chunk", len(chunks))
	}
	if got, want := chunks[0].Text, "储能设备故障码手册 > 故障码 E002"; got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
}

func TestCSVModelGroupsPreserveHeadersAndRows(t *testing.T) {
	rows := [][]string{{"device_type_code", "device_type", "event_level", "event_description"}}
	for i := 0; i < 100; i++ {
		rows = append(rows, []string{"118", "Copia-TAL-60kW", "Fault", fmt.Sprintf("fault-%d", i)})
	}
	rows = append(rows, []string{"0", "Other", "Fault", "other-fault"})
	b := tableBlock(rows, 0)
	b.Meta = map[string]any{"header_row": true}
	chunks := plan([]document.Block{headingBlock(1, "events", 0), b}, defaultTokenConfig(180, 0))
	if len(chunks) < 3 {
		t.Fatalf("expected row chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if !strings.Contains(c.Text, "device_type_code | device_type") {
			t.Fatal("missing header")
		}
		if strings.Contains(c.Text, "Copia-TAL-60kW") && strings.Contains(c.Text, "other-fault") {
			t.Fatal("mixed models")
		}
	}
	for _, r := range rows[1:] {
		count := 0
		for _, c := range chunks {
			for _, line := range strings.Split(c.Text, "\n") {
				if line == strings.Join(r, " | ") {
					count++
				}
			}
		}
		if count != 1 {
			t.Fatalf("row %v occurred %d times", r, count)
		}
	}
}
