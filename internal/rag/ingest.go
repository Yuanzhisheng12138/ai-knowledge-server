// Package rag 编排文档入库（parse -> chunk -> embed -> store）与
// 问答（retrieve -> rerank -> prompt -> stream）两条链路。
package rag

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chunk"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/embedding"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/storage"
	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
)

// ChunkingConfig 同时支持 token 预算（推荐）与 rune 预算（高级覆盖）。
// Runes.MaxRunes > 0 时优先使用 rune 配置。
type ChunkingConfig struct {
	Tokens chunk.TokenConfig
	Runes  chunk.Config
}

// EmbeddingMeta 描述写入 document_chunks 的向量来源，便于换模型后追踪。
type EmbeddingMeta struct {
	Model     string
	Version   string
	Dimension int
}

// Ingester 负责文档的解析、切分、向量化与落库。
type Ingester struct {
	db       *gorm.DB
	parser   document.Parser
	store    storage.Store
	embedder embedding.Embedder
	chunking ChunkingConfig
	meta     EmbeddingMeta
	log      zerolog.Logger
}

// NewIngester 创建文档入库编排器。
func NewIngester(
	db *gorm.DB,
	parser document.Parser,
	store storage.Store,
	embedder embedding.Embedder,
	chunking ChunkingConfig,
	meta EmbeddingMeta,
	log zerolog.Logger,
) *Ingester {
	return &Ingester{
		db:       db,
		parser:   parser,
		store:    store,
		embedder: embedder,
		chunking: chunking,
		meta:     meta,
		log:      log,
	}
}

type plannedChunk struct {
	Text string
	Page int
}

// Ingest 执行完整的文档处理流程，并同步更新文档状态。
func (i *Ingester) Ingest(ctx context.Context, docID uuid.UUID) error {
	var doc model.Document
	if err := i.db.WithContext(ctx).First(&doc, "id = ?", docID).Error; err != nil {
		return fmt.Errorf("rag: load document %s: %w", docID, err)
	}

	if err := i.setStatus(ctx, docID, model.DocumentStatusParsing, ""); err != nil {
		return err
	}

	parsed, err := i.parse(ctx, &doc)
	if err != nil {
		return i.fail(ctx, docID, model.DocumentStatusParsing, err)
	}

	planned := buildPlannedChunks(parsed, i.chunking)
	if len(planned) == 0 {
		return i.fail(ctx, docID, model.DocumentStatusChunking, errors.New("parser returned no readable content"))
	}

	if err := i.db.WithContext(ctx).Model(&model.Document{}).Where("id = ?", docID).
		Updates(map[string]any{
			"status":     model.DocumentStatusChunking,
			"page_count": parsed.Document.PageCount,
			"file_type":  parsed.Document.FileType,
			"updated_at": gorm.Expr("now()"),
		}).Error; err != nil {
		return err
	}

	if i.embedder == nil || !i.embedder.Configured() {
		return i.fail(ctx, docID, model.DocumentStatusEmbedding,
			fmt.Errorf("%w: set EMBEDDING_BASE_URL/EMBEDDING_MODEL to enable vector indexing", embedding.ErrNotConfigured))
	}

	if err := i.setStatus(ctx, docID, model.DocumentStatusEmbedding, ""); err != nil {
		return err
	}

	vectors, err := i.embedAll(ctx, planned)
	if err != nil {
		return i.fail(ctx, docID, model.DocumentStatusEmbedding, err)
	}

	chunks := make([]model.DocumentChunk, 0, len(planned))
	for idx, p := range planned {
		chunks = append(chunks, model.DocumentChunk{
			ID:                 uuid.New(),
			DocumentID:         doc.ID,
			KnowledgeBaseID:    doc.KnowledgeBaseID,
			ChunkIndex:         idx,
			Content:            p.Text,
			Page:               p.Page,
			TokenCount:         chunk.EstimateTokens(p.Text),
			EmbeddingModel:     i.meta.Model,
			EmbeddingVersion:   i.meta.Version,
			EmbeddingDimension: len(vectors[idx]),
			Embedding:          pgvector.NewVector(vectors[idx]),
		})
	}

	err = i.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("document_id = ?", docID).Delete(&model.DocumentChunk{}).Error; err != nil {
			return err
		}
		if err := tx.CreateInBatches(chunks, 100).Error; err != nil {
			return err
		}
		return tx.Model(&model.Document{}).Where("id = ?", docID).
			Updates(map[string]any{
				"status":        model.DocumentStatusReady,
				"error_message": "",
				"chunk_count":   len(chunks),
				"page_count":    parsed.Document.PageCount,
				"updated_at":    gorm.Expr("now()"),
			}).Error
	})
	if err != nil {
		return i.fail(ctx, docID, model.DocumentStatusEmbedding, err)
	}

	i.log.Info().Str("document_id", docID.String()).Int("chunks", len(chunks)).Msg("document ingested")
	return nil
}

func (i *Ingester) parse(ctx context.Context, doc *model.Document) (*document.ParseResult, error) {
	if i.parser == nil || !i.parser.Configured() {
		return nil, errors.New("parser is not configured (set PARSER_BASE_URL)")
	}
	if doc.StorageKey == "" {
		return nil, errors.New("document has no storage key")
	}

	rc, err := i.store.Get(ctx, doc.StorageKey)
	if err != nil {
		return nil, fmt.Errorf("read stored file: %w", err)
	}
	defer rc.Close()

	return i.parser.Parse(ctx, doc.Filename, rc)
}

// embedAll 调用 embedding 适配器（批大小与重试由适配器内部处理）并校验维度。
func (i *Ingester) embedAll(ctx context.Context, planned []plannedChunk) ([][]float32, error) {
	texts := make([]string, 0, len(planned))
	for _, p := range planned {
		texts = append(texts, p.Text)
	}

	vectors, err := i.embedder.EmbedDocuments(ctx, texts)
	if err != nil {
		return nil, fmt.Errorf("embed %d chunks: %w", len(texts), err)
	}
	if len(vectors) != len(texts) {
		return nil, fmt.Errorf("embedding returned %d vectors for %d texts", len(vectors), len(texts))
	}
	for idx, v := range vectors {
		if i.meta.Dimension > 0 && len(v) != i.meta.Dimension {
			return nil, fmt.Errorf("embedding dimension mismatch at chunk %d: got %d, want %d (check EMBEDDING_DIM)", idx, len(v), i.meta.Dimension)
		}
	}
	return vectors, nil
}

func (i *Ingester) setStatus(ctx context.Context, docID uuid.UUID, status, errMsg string) error {
	return i.db.WithContext(ctx).Model(&model.Document{}).Where("id = ?", docID).
		Updates(map[string]any{
			"status":        status,
			"error_message": errMsg,
			"updated_at":    gorm.Expr("now()"),
		}).Error
}

func (i *Ingester) fail(ctx context.Context, docID uuid.UUID, stage string, cause error) error {
	msg := truncateRunes(cause.Error(), 2000)
	i.log.Error().Err(cause).Str("document_id", docID.String()).Str("stage", stage).Msg("document ingestion failed")
	// 使用独立上下文更新状态，避免原 ctx 已取消导致状态停留在处理中。
	updateCtx := context.WithoutCancel(ctx)
	if err := i.setStatus(updateCtx, docID, model.DocumentStatusFailed, msg); err != nil {
		i.log.Error().Err(err).Str("document_id", docID.String()).Msg("failed to persist document failure status")
	}
	return cause
}

func buildPlannedChunks(parsed *document.ParseResult, cfg ChunkingConfig) []plannedChunk {
	planned := make([]plannedChunk, 0, len(parsed.Blocks))
	for _, block := range parsed.Blocks {
		text := blockText(block)
		if text == "" {
			continue
		}

		var chunks []chunk.Chunk
		if cfg.Runes.MaxRunes > 0 {
			chunks = chunk.Split(text, cfg.Runes)
		} else {
			chunks = chunk.SplitByTokens(text, cfg.Tokens)
		}
		for _, c := range chunks {
			planned = append(planned, plannedChunk{Text: c.Text, Page: block.Page})
		}
	}
	return planned
}

func blockText(block document.Block) string {
	var parts []string
	if text := strings.TrimSpace(block.Text); text != "" {
		parts = append(parts, text)
	}
	if block.Table != nil {
		for _, row := range block.Table.Rows {
			parts = append(parts, strings.Join(row, " | "))
		}
	}
	return strings.Join(parts, "\n")
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}
