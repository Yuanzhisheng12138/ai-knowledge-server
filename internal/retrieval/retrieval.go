// Package retrieval 提供 pgvector 向量检索与 PostgreSQL 全文检索的混合入口。
package retrieval

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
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

// 默认检索参数（文档 12.1 / 12.7）。
const (
	defaultVectorTopK  = 30
	defaultKeywordTopK = 30
	defaultFusionK     = 60
	defaultRerankTopN  = 5
)

// Config 控制混合召回的规模与 RRF 融合参数。
type Config struct {
	// VectorTopK 是向量召回条数（默认 30）。
	VectorTopK int
	// KeywordTopK 是关键词召回条数（默认 30）。
	KeywordTopK int
	// FusionK 是 RRF 公式中的常数 k（默认 60）。
	FusionK int
	// RerankTopN 是融合后交给重排保留的条数（默认 5），供 rag 使用。
	RerankTopN int
}

func (c Config) normalized() Config {
	if c.VectorTopK <= 0 {
		c.VectorTopK = defaultVectorTopK
	}
	if c.KeywordTopK <= 0 {
		c.KeywordTopK = defaultKeywordTopK
	}
	if c.FusionK <= 0 {
		c.FusionK = defaultFusionK
	}
	if c.RerankTopN <= 0 {
		c.RerankTopN = defaultRerankTopN
	}
	return c
}

// Service 负责混合检索编排。
type Service struct {
	db       *gorm.DB
	embedder embedding.Embedder
	cfg      Config
	log      zerolog.Logger
}

// NewService 创建检索服务。
func NewService(db *gorm.DB, embedder embedding.Embedder, cfg Config, log zerolog.Logger) *Service {
	return &Service{db: db, embedder: embedder, cfg: cfg.normalized(), log: log}
}

// Search 是混合检索入口：向量召回与关键词召回各自独立执行，
// 再用 RRF 融合并去重。
//
// limit > 0 时截断返回条数；limit <= 0 时返回全部融合结果，供上层重排使用。
// 单路失败只告警并使用另一路；两路都失败才返回错误。
func (s *Service) Search(ctx context.Context, kbID uuid.UUID, query string, limit int) ([]Result, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []Result{}, nil
	}

	// Event dictionaries require exact identity, not similarity to a different model.
	identifiers := EventIdentifiers(query)
	for _, identifier := range identifiers {
		var exact []Result
		args := []any{kbID, "ready", "%" + escapeLike(identifier) + ";%"}
		ranking := []string{"0"}
		// 型号确定后，优先取实际观测到的中文事件，而非总把 Fault 块排在 Alarm 前面。
		for _, term := range QueryTerms(query) {
			han := false
			for _, r := range term {
				if unicode.Is(unicode.Han, r) {
					han = true
					break
				}
			}
			if !han || len([]rune(term)) < 2 {
				continue
			}
			ranking = append(ranking, `CASE WHEN c.content ILIKE ? ESCAPE '\' THEN 1 ELSE 0 END`)
			args = append(args, "%"+escapeLike(term)+"%")
		}
		err := s.db.WithContext(ctx).Raw(`SELECT c.id AS chunk_id,c.document_id,
            d.filename AS document_name,NULLIF(c.page,0) AS page,c.content,1.0 AS score
            FROM document_chunks c JOIN documents d ON d.id=c.document_id
            WHERE c.knowledge_base_id=? AND d.status=? AND c.content ILIKE ? ESCAPE '\'
            ORDER BY (`+strings.Join(ranking, " + ")+`) DESC,
            c.chunk_index LIMIT 30`, args...).Scan(&exact).Error
		if err != nil {
			return nil, fmt.Errorf("retrieval: exact event lookup: %w", err)
		}
		if len(exact) > 0 {
			if limit > 0 && len(exact) > limit {
				exact = exact[:limit]
			}
			return exact, nil
		}
	}
	vectorRecall := func() ([]Result, error) {
		return s.VectorSearch(ctx, kbID, query, s.cfg.VectorTopK)
	}
	keywordRecall := func() ([]Result, error) {
		return s.KeywordSearch(ctx, kbID, query, s.cfg.KeywordTopK)
	}
	return combine(vectorRecall, keywordRecall, s.cfg.FusionK, limit, s.log)
}

// combine 执行两路召回并按 RRF 融合。抽成独立函数便于单元测试。
func combine(vectorRecall, keywordRecall func() ([]Result, error), fusionK, limit int, log zerolog.Logger) ([]Result, error) {
	vectorResults, vectorErr := vectorRecall()
	if vectorErr != nil {
		if errors.Is(vectorErr, embedding.ErrNotConfigured) {
			log.Debug().Msg("vector recall skipped: embedding is not configured")
		} else {
			log.Warn().Err(vectorErr).Msg("vector recall failed, continuing with keyword recall")
		}
	}

	keywordResults, keywordErr := keywordRecall()
	if keywordErr != nil {
		log.Warn().Err(keywordErr).Msg("keyword recall failed, continuing with vector recall")
	}

	if vectorErr != nil && keywordErr != nil {
		return nil, fmt.Errorf("retrieval: both recall paths failed: vector: %v; keyword: %w", vectorErr, keywordErr)
	}

	fused := FuseRRF(fusionK, vectorResults, keywordResults)
	if limit > 0 && len(fused) > limit {
		fused = fused[:limit]
	}
	if fused == nil {
		fused = []Result{}
	}
	return fused, nil
}

// FuseRRF 使用 Reciprocal Rank Fusion 合并多路排名：score = Σ 1/(k+rank)。
// 同一 chunk_id 只保留一次，分数累加；结果按融合分数降序（同分按 chunk id 稳定排序）。
func FuseRRF(k int, lists ...[]Result) []Result {
	if k <= 0 {
		k = defaultFusionK
	}

	type entry struct {
		result Result
		score  float64
	}
	byID := make(map[uuid.UUID]*entry)

	for _, list := range lists {
		for rank, r := range list {
			contribution := 1.0 / float64(k+rank+1)
			if existing, ok := byID[r.ChunkID]; ok {
				existing.score += contribution
				continue
			}
			byID[r.ChunkID] = &entry{result: r, score: contribution}
		}
	}

	fused := make([]Result, 0, len(byID))
	for _, e := range byID {
		result := e.result
		result.Score = e.score
		fused = append(fused, result)
	}
	sort.SliceStable(fused, func(i, j int) bool {
		if fused[i].Score != fused[j].Score {
			return fused[i].Score > fused[j].Score
		}
		return fused[i].ChunkID.String() < fused[j].ChunkID.String()
	})
	return fused
}

// VectorSearch 使用 pgvector 余弦距离检索。
func (s *Service) VectorSearch(ctx context.Context, kbID uuid.UUID, query string, topK int) ([]Result, error) {
	if s.embedder == nil || !s.embedder.Configured() {
		return nil, embedding.ErrNotConfigured
	}
	vector, err := s.embedder.EmbedQuery(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("retrieval: embed query: %w", err)
	}
	if len(vector) == 0 {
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
		pgvector.NewVector(vector), kbID, "ready", pgvector.NewVector(vector), topK).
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

var eventCodePattern = regexp.MustCompile(`(?i)device_type_code\s*[=:]\s*["']?([0-9]+)`)
var modelNamePattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9]*(?:[-_][A-Za-z0-9]+)+`)

// EventIdentifiers avoids treating unrelated numeric measurements as device codes.
func EventIdentifiers(query string) []string {
	out := []string{}
	for _, match := range eventCodePattern.FindAllStringSubmatch(query, -1) {
		out = append(out, "device_type_code="+match[1])
	}
	for _, name := range modelNamePattern.FindAllString(query, -1) {
		if name == "device_type_code" || name == "device_type_name" || name == "device_type" {
			continue
		}
		out = append(out, "device_type="+name, "device_type_name="+name)
	}
	return out
}
