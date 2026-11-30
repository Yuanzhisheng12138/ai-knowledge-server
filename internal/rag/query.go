package rag

import (
	"context"
	"fmt"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rerank"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/retrieval"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

const (
	maxContextCitations = 5
	maxContextRunes     = 6000
)

// Citation 是回答引用的文档片段。
type Citation struct {
	DocumentID   uuid.UUID `json:"document_id"`
	DocumentName string    `json:"document_name"`
	ChunkID      uuid.UUID `json:"chunk_id"`
	// Page 为 1 基页码；无页码信息时为 nil（JSON null）。
	Page    *int    `json:"page"`
	Snippet string  `json:"snippet"`
	Score   float64 `json:"score"`
}

// Query 是一次问答请求。
type Query struct {
	KnowledgeBaseID uuid.UUID
	Question        string
	History         []llm.Message
}

// Answer 是问答结果。
type Answer struct {
	Content   string
	Citations []Citation
}

// Emitter 把事件推送给调用方（API 层映射为 SSE）。
type Emitter func(event string, data any) error

type citationsEvent struct {
	Citations []Citation `json:"citations"`
}

type deltaEvent struct {
	Content string `json:"content"`
}

// Config 是问答编排配置。
type Config struct {
	// RerankTopN 是重排后保留的候选数（默认 5）。
	RerankTopN int
	// RerankRequired 为 true 时重排失败直接报错；false 时降级为原召回顺序。
	RerankRequired bool
}

// Retriever 是检索依赖（便于测试替换）。
type Retriever interface {
	Search(ctx context.Context, kbID uuid.UUID, query string, topK int) ([]retrieval.Result, error)
}

// Service 编排检索、重排与模型生成。
type Service struct {
	retriever Retriever
	reranker  rerank.Reranker
	llm       llm.Client
	cfg       Config
	log       zerolog.Logger
}

// NewService 创建问答编排服务。
func NewService(retriever Retriever, reranker rerank.Reranker, llmClient llm.Client, cfg Config, log zerolog.Logger) *Service {
	if cfg.RerankTopN <= 0 {
		cfg.RerankTopN = 5
	}
	return &Service{retriever: retriever, reranker: reranker, llm: llmClient, cfg: cfg, log: log}
}

// Stream 执行检索与流式生成，先推送 citations 事件，再逐段推送 delta 事件。
func (s *Service) Stream(ctx context.Context, q Query, emit Emitter) (*Answer, error) {
	if s.llm == nil {
		return nil, fmt.Errorf("rag: llm client is not configured")
	}

	// limit=0 表示返回全部融合候选，交由重排按 RETRIEVAL_RERANK_TOP_N 截断。
	results, err := s.retriever.Search(ctx, q.KnowledgeBaseID, q.Question, 0)
	if err != nil {
		return nil, fmt.Errorf("rag: retrieve: %w", err)
	}

	results, err = s.rerank(ctx, q.Question, results)
	if err != nil {
		return nil, err
	}
	if len(results) > maxContextCitations {
		results = results[:maxContextCitations]
	}

	citations := make([]Citation, 0, len(results))
	for _, r := range results {
		citations = append(citations, Citation{
			DocumentID:   r.DocumentID,
			DocumentName: r.DocumentName,
			ChunkID:      r.ChunkID,
			Page:         r.Page,
			Snippet:      truncateRunes(r.Content, 200),
			Score:        r.Score,
		})
	}

	if err := emit("citations", citationsEvent{Citations: citations}); err != nil {
		return nil, err
	}

	var answer strings.Builder
	err = s.llm.ChatStream(ctx, buildMessages(q.History, q.Question, results), func(delta string) error {
		answer.WriteString(delta)
		return emit("delta", deltaEvent{Content: delta})
	})
	if err != nil {
		return &Answer{Content: answer.String(), Citations: citations}, fmt.Errorf("rag: llm stream: %w", err)
	}

	return &Answer{Content: answer.String(), Citations: citations}, nil
}

// rerank 对召回结果重排，返回最多 RerankTopN 条。
// 未配置或调用失败时：RERANK_REQUIRED=false 降级为原顺序，true 返回错误。
func (s *Service) rerank(ctx context.Context, question string, results []retrieval.Result) ([]retrieval.Result, error) {
	if len(results) <= 1 {
		return results, nil
	}
	if s.reranker == nil || !s.reranker.Configured() {
		if s.cfg.RerankRequired {
			return nil, fmt.Errorf("rag: RERANK_REQUIRED=true but RERANK_BASE_URL is not configured")
		}
		return results, nil
	}

	texts := make([]string, 0, len(results))
	for _, r := range results {
		texts = append(texts, r.Content)
	}
	ranked, err := s.reranker.Rerank(ctx, question, texts, s.cfg.RerankTopN)
	if err != nil {
		if s.cfg.RerankRequired {
			return nil, fmt.Errorf("rag: rerank failed (RERANK_REQUIRED=true): %w", err)
		}
		s.log.Warn().Err(err).Msg("rerank failed, keeping retrieval order")
		return results, nil
	}
	if len(ranked) == 0 {
		return results, nil
	}

	out := make([]retrieval.Result, 0, len(ranked))
	for _, item := range ranked {
		if item.Index < 0 || item.Index >= len(results) {
			continue
		}
		result := results[item.Index]
		result.Score = item.Score
		out = append(out, result)
	}
	if len(out) == 0 {
		return results, nil
	}
	// 防御性截断：即使重排服务不遵守 top_n，也只保留配置的条数。
	if s.cfg.RerankTopN > 0 && len(out) > s.cfg.RerankTopN {
		out = out[:s.cfg.RerankTopN]
	}
	return out, nil
}

func buildMessages(history []llm.Message, question string, results []retrieval.Result) []llm.Message {
	system := "你是一个知识库问答助手。请优先依据提供的参考资料回答；资料不足时要明确说明，不要编造。"

	if len(results) == 0 {
		system += "\n\n当前没有检索到相关的知识库资料。"
	} else {
		var b strings.Builder
		b.WriteString("\n\n参考资料：")
		total := 0
		for idx, r := range results {
			snippet := truncateRunes(r.Content, 1200)
			n := len([]rune(snippet))
			if total+n > maxContextRunes {
				break
			}
			total += n
			page := ""
			if r.Page != nil && *r.Page > 0 {
				page = fmt.Sprintf("（第 %d 页）", *r.Page)
			}
			fmt.Fprintf(&b, "\n[%d] 文档：%s%s\n%s", idx+1, r.DocumentName, page, snippet)
		}
		system += b.String()
	}

	messages := []llm.Message{{Role: "system", Content: system}}
	start := len(history) - 6
	if start < 0 {
		start = 0
	}
	for _, m := range history[start:] {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		messages = append(messages, m)
	}
	messages = append(messages, llm.Message{Role: "user", Content: question})
	return messages
}
