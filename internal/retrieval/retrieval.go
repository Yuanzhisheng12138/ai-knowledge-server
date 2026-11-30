// Package retrieval 提供 pgvector 向量检索与 PostgreSQL 全文检索的混合入口。
package retrieval

import (
	"context"
	"fmt"
	"strings"
	"unicode"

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
	// Page 为 1 基页码；文档无页码信息时为 nil，JSON 输出 null。
	Page    *int    `json:"page"`
	Content string  `json:"content"`
	Score   float64 `json:"score"`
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
       NULLIF(c.page, 0) AS page,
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

// KeywordSearch 使用 PostgreSQL 全文检索。
//
// 查询词之间使用 OR 语义：中文没有空格分词，同一问题的不同关键词常落在不同
// chunk 中，AND 语义会直接漏召回（例如「E002 逆变器过温」）。
// 排序仍以 ts_rank 为基础，并叠加整句命中（ILIKE 完整短语）的权重。
// 中文分词仍使用 simple 配置，zhparser / pg_jieba 属于阶段二。
func (s *Service) KeywordSearch(ctx context.Context, kbID uuid.UUID, query string, topK int) ([]Result, error) {
	terms := QueryTerms(query)
	if len(terms) == 0 {
		return []Result{}, nil
	}

	tsQuery := BuildORTSQuery(terms)
	phrase := "%" + escapeLike(strings.TrimSpace(query)) + "%"

	var results []Result
	err := s.db.WithContext(ctx).Raw(`
SELECT c.id AS chunk_id,
       c.document_id,
       d.filename AS document_name,
       NULLIF(c.page, 0) AS page,
       c.content,
       ts_rank(to_tsvector('simple', c.content), to_tsquery('simple', ?))
           + CASE WHEN c.content ILIKE ? ESCAPE '\' THEN 1.0 ELSE 0.0 END AS score
FROM document_chunks c
JOIN documents d ON d.id = c.document_id
WHERE c.knowledge_base_id = ?
  AND d.status = ?
  AND to_tsvector('simple', c.content) @@ to_tsquery('simple', ?)
ORDER BY score DESC, c.chunk_index ASC
LIMIT ?`, tsQuery, phrase, kbID, "ready", tsQuery, topK).
		Scan(&results).Error
	if err != nil {
		return nil, fmt.Errorf("retrieval: keyword search: %w", err)
	}
	if len(results) > 0 {
		return results, nil
	}

	// 全文检索对中文效果有限（整段中文是一个 lexeme），再用每个词做子串匹配兜底。
	return s.keywordFallback(ctx, kbID, terms, topK)
}

// keywordFallback 对查询词做 OR 的 ILIKE 子串匹配。
func (s *Service) keywordFallback(ctx context.Context, kbID uuid.UUID, terms []string, topK int) ([]Result, error) {
	conditions := make([]string, 0, len(terms))
	args := []any{kbID, "ready"}
	for _, term := range terms {
		conditions = append(conditions, `c.content ILIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(term)+"%")
	}
	args = append(args, topK)

	query := fmt.Sprintf(`
SELECT c.id AS chunk_id,
       c.document_id,
       d.filename AS document_name,
       NULLIF(c.page, 0) AS page,
       c.content,
       0.0 AS score
FROM document_chunks c
JOIN documents d ON d.id = c.document_id
WHERE c.knowledge_base_id = ?
  AND d.status = ?
  AND (%s)
ORDER BY c.chunk_index ASC
LIMIT ?`, strings.Join(conditions, " OR "))

	var results []Result
	if err := s.db.WithContext(ctx).Raw(query, args...).Scan(&results).Error; err != nil {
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

// maxQueryTerms 限制单次关键词检索的 term 数，避免超长查询构造出过大的 tsquery。
const maxQueryTerms = 32

// QueryTerms 把查询按「字母/数字/下划线」切分为词，并转小写去重。
//
// 该切分与 PostgreSQL 'simple' 解析器对中英文的处理一致：连续的中日韩字符
// 视为一个词，英文与数字组成一个词。标点仅作为分隔符。
func QueryTerms(query string) []string {
	seen := make(map[string]struct{})
	terms := make([]string, 0, 8)

	var current strings.Builder
	flush := func() {
		if current.Len() == 0 {
			return
		}
		term := strings.ToLower(current.String())
		current.Reset()
		if _, ok := seen[term]; ok {
			return
		}
		seen[term] = struct{}{}
		terms = append(terms, term)
	}

	for _, r := range query {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			current.WriteRune(r)
			continue
		}
		flush()
	}
	flush()

	if len(terms) > maxQueryTerms {
		terms = terms[:maxQueryTerms]
	}
	return terms
}

// BuildORTSQuery 把词列表拼成 OR 语义的 to_tsquery 输入，例如 'e002' | '逆变器过温'。
// QueryTerms 只保留字母/数字/下划线，因此可以安全地用单引号包裹。
func BuildORTSQuery(terms []string) string {
	quoted := make([]string, 0, len(terms))
	for _, term := range terms {
		if term == "" {
			continue
		}
		quoted = append(quoted, "'"+strings.ReplaceAll(term, "'", "''")+"'")
	}
	return strings.Join(quoted, " | ")
}
