package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chat"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rag"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type createSessionRequest struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Title           string `json:"title"`
}

type postMessageRequest struct {
	Content string `json:"content"`
}

func (s *Server) createChatSession(c *gin.Context) {
	var req createSessionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.badRequest(c, "invalid request body")
		return
	}
	kbID, err := uuid.Parse(strings.TrimSpace(req.KnowledgeBaseID))
	if err != nil {
		s.badRequest(c, "knowledge_base_id is required")
		return
	}

	session, err := s.Chat.CreateSession(c.Request.Context(), currentUserID(c), kbID, req.Title)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, session)
}

func (s *Server) listChatSessions(c *gin.Context) {
	var kbID uuid.UUID
	if raw := strings.TrimSpace(c.Query("knowledge_base_id")); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			s.badRequest(c, "invalid knowledge_base_id")
			return
		}
		kbID = parsed
	}

	items, err := s.Chat.ListSessions(c.Request.Context(), currentUserID(c), kbID)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (s *Server) listMessages(c *gin.Context) {
	convID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	items, err := s.Chat.Messages(c.Request.Context(), currentUserID(c), convID)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// postMessage 以 SSE 返回流式回答：
// delta -> citations -> done，异常时为 error。
func (s *Server) postMessage(c *gin.Context) {
	convID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}

	var req postMessageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.badRequest(c, "invalid request body")
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		s.badRequest(c, "content is required")
		return
	}

	ctx := c.Request.Context()
	userID := currentUserID(c)

	conv, err := s.Chat.GetSession(ctx, userID, convID)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	history, err := s.Chat.History(ctx, conv.ID, 10)
	if err != nil {
		s.internalError(c, err)
		return
	}
	if _, err := s.Chat.AddMessage(ctx, conv.ID, model.RoleUser, content); err != nil {
		s.internalError(c, err)
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	emit := func(event string, data any) error {
		return writeSSE(c, event, data)
	}

	answer, streamErr := s.RAG.Stream(ctx, rag.Query{
		KnowledgeBaseID: conv.KnowledgeBaseID,
		Question:        content,
		History:         toLLMMessages(history),
	}, emit)

	// 客户端断开或上游失败时仍尽量保存已生成的部分内容。
	persistCtx := context.WithoutCancel(ctx)
	if streamErr != nil {
		s.Log.Error().Err(streamErr).Str("conversation_id", conv.ID.String()).Msg("chat stream failed")
		_ = writeSSE(c, "error", gin.H{"message": streamErr.Error()})
		if answer != nil && strings.TrimSpace(answer.Content) != "" {
			_, _ = s.Chat.AddAssistantMessage(persistCtx, conv.ID, answer.Content, toChatCitations(answer.Citations))
		}
		return
	}

	saved, err := s.Chat.AddAssistantMessage(persistCtx, conv.ID, answer.Content, toChatCitations(answer.Citations))
	if err != nil {
		s.Log.Error().Err(err).Msg("failed to persist assistant message")
		_ = writeSSE(c, "error", gin.H{"message": "failed to persist assistant message"})
		return
	}
	_ = writeSSE(c, "done", gin.H{"message_id": saved.ID})
}

func toLLMMessages(rows []model.Message) []llm.Message {
	out := make([]llm.Message, 0, len(rows))
	for _, m := range rows {
		out = append(out, llm.Message{Role: m.Role, Content: m.Content})
	}
	return out
}

func toChatCitations(items []rag.Citation) []chat.Citation {
	out := make([]chat.Citation, 0, len(items))
	for _, c := range items {
		out = append(out, chat.Citation{
			DocumentID:   c.DocumentID,
			DocumentName: c.DocumentName,
			ChunkID:      c.ChunkID,
			Page:         c.Page,
			Snippet:      c.Snippet,
			Score:        c.Score,
		})
	}
	return out
}
