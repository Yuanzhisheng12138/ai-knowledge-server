// Package retrieval 提供 pgvector 向量检索与 PostgreSQL 全文检索的混合入口。
package retrieval

import (
	"context"
	"fmt"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/embedding"
	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
)

// Result 是一条检索结果，字段与 API 契约保持一致。
type Result struct {
	ChunkID      uuid.UUID `json:"chunk_id"`
	DocumentID   uuid.UUID `json:"document_id"`
	DocumentName string    `json:"document_name"`
	Page         int       `json:"page"`
	Content      string    `json:"content"`
	Score        float64   `json:"score"`
}

// Service 负责检索编排。
type Service struct {
	db       *gorm.DB
	embedder embedding.Embedder
	log      zerolog.Logger
}

// NewService 创建检索服务。
func NewService(db *gorm.DB, embedder embedding.Embedder, log zerolog.Logger) *Service {
	return &Service{db: db, embedder: embedder, log: log}
}

// Search 是混合检索入口：
//   - Embedding 可用时优先向量检索，失败或为空时回退关键词检索；
//   - TODO(stage2): 接入向量/关键词加权融合（RRF）并重排。
func (s *Service) Search(ctx context.Context, kbID uuid.UUID, query string, topK int) ([]Result, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []Result{}, nil
	}
	if topK <= 0 {
		topK = 5
	}
	if topK > 50 {
		topK = 50
	}

	if s.embedder != nil && s.embedder.Configured() {
		results, err := s.VectorSearch(ctx, kbID, query, topK)
		if err != nil {
			s.log.Warn().Err(err).Msg("vector search failed, falling back to keyword search")
		} else if len(results) > 0 {
			return results, nil
		}
	}

	results, err := s.KeywordSearch(ctx, kbID, query, topK)
	if err != nil {
		return nil, err
	}
	if results == nil {
		results = []Result{}
	}
	return results, nil
}

// VectorSearch 使用 pgvector 余弦距离检索。
func (s *Service) VectorSearch(ctx context.Context, kbID uuid.UUID, query string, topK int) ([]Result, error) {
	if s.embedder == nil || !s.embedder.Configured() {
		return nil, embedding.ErrNotConfigured
	}
	vectors, err := s.embedder.Embed(ctx, []string{query})
	if err != nil {
		return nil, fmt.Errorf("retrieval: embed query: %w", err)
	}
	if len(vectors) != 1 || len(vectors[0]) == 0 {
		return nil, fmt.Errorf("retrieval: empty query embedding")
	}

	var results []Result
	err = s.db.WithContext(ctx).Raw(`
SELECT c.id AS chunk_id,
       c.document_id,
       d.filename AS document_name,
       c.page,
       c.content,
       1 - (c.embedding <=> ?) AS score
FROM document_chunks c
JOIN documents d ON d.id = c.document_id
WHERE c.knowledge_base_id = ?
  AND c.embedding IS NOT NULL
  AND d.status = ?
ORDER BY c.embedding <=> ?
LIMIT ?`,
		pgvector.NewVector(vectors[0]), kbID, "ready", pgvector.NewVector(vectors[0]), topK).
		Scan(&results).Error
	if err != nil {
		return nil, fmt.Errorf("retrieval: vector search: %w", err)
	}
	if results == nil {
		results = []Result{}
	}
	return results, nil
}

// KeywordSearch 使用 PostgreSQL 全文检索；中文分词依赖 simple 配置，
// 生产环境建议替换为 zhparser / pg_jieba 字典。
func (s *Service) KeywordSearch(ctx context.Context, kbID uuid.UUID, query string, topK int) ([]Result, error) {
	var results []Result
	err := s.db.WithContext(ctx).Raw(`
SELECT c.id AS chunk_id,
       c.document_id,
       d.filename AS document_name,
       c.page,
       c.content,
       ts_rank(to_tsvector('simple', c.content), websearch_to_tsquery('simple', ?)) AS score
FROM document_chunks c
JOIN documents d ON d.id = c.document_id
WHERE c.knowledge_base_id = ?
  AND d.status = ?
  AND to_tsvector('simple', c.content) @@ websearch_to_tsquery('simple', ?)
ORDER BY score DESC
LIMIT ?`, query, kbID, "ready", query, topK).
		Scan(&results).Error
	if err != nil {
		return nil, fmt.Errorf("retrieval: keyword search: %w", err)
	}
	if len(results) > 0 {
		return results, nil
	}

	// 全文检索对中文效果有限，再退一步用 ILIKE 保证可用性。
	like := "%" + escapeLike(query) + "%"
	err = s.db.WithContext(ctx).Raw(`
SELECT c.id AS chunk_id,
       c.document_id,
       d.filename AS document_name,
       c.page,
       c.content,
       0.0 AS score
FROM document_chunks c
JOIN documents d ON d.id = c.document_id
WHERE c.knowledge_base_id = ?
  AND d.status = ?
  AND c.content ILIKE ? ESCAPE '\'
ORDER BY c.chunk_index
LIMIT ?`, kbID, "ready", like, topK).
		Scan(&results).Error
	if err != nil {
		return nil, fmt.Errorf("retrieval: fallback search: %w", err)
	}
	if results == nil {
		results = []Result{}
	}
	return results, nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
