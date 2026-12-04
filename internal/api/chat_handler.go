package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chat"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/observation"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rag"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type createSessionRequest struct {
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Title           string `json:"title"`
}

type postMessageRequest struct {
	Content string `json:"content"`
	// Attachments 是随问题提交的观测证据（监控截图 / 面板链接）。
	Attachments []attachmentPayload `json:"attachments"`
}

type attachmentPayload struct {
	// Kind 为 "image" 或 "link"，缺省按 image 处理。
	Kind string `json:"kind"`
	// Filename 是截图文件名（可选）。
	Filename string `json:"filename"`
	// MediaType 是图片类型（可选，服务端以魔数嗅探为准）。
	MediaType string `json:"media_type"`
	// DataBase64 是图片的 base64 编码（kind=image 必填，支持带 data URL 前缀）。
	DataBase64 string `json:"data_base64"`
	// URL 是 Grafana 面板链接（kind=link 必填）。
	URL string `json:"url"`
}

// 单条提问允许的最大请求体：3 张 8 MiB 图片按 base64 膨胀后仍有余量。
const maxChatBodyBytes int64 = 40 << 20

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
// 若请求附带截图 / 面板链接，会先推送 attachments 事件（视觉抽取结果）。
func (s *Server) postMessage(c *gin.Context) {
	convID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxChatBodyBytes)
	var req postMessageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			fail(c, http.StatusRequestEntityTooLarge, CodeFileTooLarge, "request body is too large")
			return
		}
		s.badRequest(c, "invalid request body")
		return
	}

	content := strings.TrimSpace(req.Content)
	inputs, err := parseAttachments(req.Attachments)
	if err != nil {
		s.badRequest(c, err.Error())
		return
	}
	if content == "" && len(inputs) == 0 {
		s.badRequest(c, "content or attachments is required")
		return
	}
	if content == "" {
		content = "请分析我附带的监控资料，指出异常指标、时间区间与可能原因。"
	}

	ctx := c.Request.Context()
	userID := currentUserID(c)

	conv, err := s.Chat.GetSession(ctx, userID, convID)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	if strings.HasPrefix(content, "/grafana") || grafanaChatURL.MatchString(content) ||
		slices.ContainsFunc(inputs, func(input observation.Input) bool { return input.Kind == model.AttachmentKindLink }) {
		s = s.bindGrafanaScopes(c, conv.KnowledgeBaseID)
		if s == nil {
			return
		}
	}
	question := content
	var grafanaAlias string
	var grafanaTarget grafana.MCPTarget
	var grafanaTargets []grafana.MCPTarget
	var grafanaWindow time.Duration
	commandLine, remaining, _ := strings.Cut(content, "\n")
	if fields := strings.Fields(commandLine); len(fields) > 0 && fields[0] == "/grafana" {
		if len(fields) != 3 {
			s.badRequest(c, "用法：/grafana <面板别名> <最近时长，例如 1h>，问题写在下一行")
			return
		}
		grafanaAlias = fields[1]
		grafanaWindow, err = time.ParseDuration(fields[2])
		if err != nil || grafanaWindow < time.Minute || grafanaWindow > 24*time.Hour {
			s.badRequest(c, "Grafana 查询时长须在 1m 到 24h 之间")
			return
		}
		if err := s.Knowledge.Authorize(ctx, userID, conv.KnowledgeBaseID); err != nil {
			s.serviceError(c, err)
			return
		}
		target, found, err := s.findGrafanaTarget(ctx, conv.KnowledgeBaseID, grafanaAlias)
		if err != nil {
			s.internalError(c, err)
			return
		}
		if !found || s.Observations == nil {
			s.badRequest(c, "此知识库未配置该 Grafana 面板别名")
			return
		}
		grafanaTarget = target

		question = strings.TrimSpace(remaining)
		if question == "" {
			question = "请分析刚查询到的 Grafana 面板，指出主要变化、异常及其时间。"
		}
	}
	if s.Observations != nil && s.GrafanaMCP.HasScope(conv.KnowledgeBaseID) {
		var consumed int
		grafanaTargets, consumed, err = s.resolveChatGrafana(ctx, userID, conv.KnowledgeBaseID, grafanaTarget, content, inputs)
		if err != nil {
			if errors.Is(err, knowledge.ErrForbidden) || errors.Is(err, knowledge.ErrNotFound) {
				s.serviceError(c, err)
			} else {
				s.badRequest(c, err.Error())
			}
			return
		}
		if consumed >= 0 {
			inputs = append(inputs[:consumed], inputs[consumed+1:]...)
		}
	}
	if len(grafanaTargets) > 0 && len(inputs) > s.Observations.MaxAttachments() {
		s.badRequest(c, "Grafana 证据与附件合计超过单条消息上限")
		return
	}

	history, err := s.Chat.History(ctx, conv.ID, 10)
	if err != nil {
		s.internalError(c, err)
		return
	}

	// 早前消息附带的证据要一并带给模型，否则追问时它会误判"从未拿到过监控数据"。
	historical := s.historicalObservations(ctx, history)

	userMsg, err := s.Chat.AddMessage(ctx, conv.ID, model.RoleUser, content)
	if err != nil {
		s.internalError(c, err)
		return
	}

	// 视觉抽取失败或未配置时只降级，不阻断提问。
	var records []observation.Record
	if len(inputs) > 0 && s.Observations != nil {
		records, err = s.Observations.Ingest(ctx, conv.ID, userMsg.ID, question, inputs)
		if err != nil {
			if errors.Is(err, observation.ErrTooManyAttachments) ||
				errors.Is(err, observation.ErrEmptyAttachment) ||
				errors.Is(err, vision.ErrUnsupportedImage) ||
				errors.Is(err, vision.ErrImageTooLarge) {
				s.badRequest(c, err.Error())
				return
			}
			s.Log.Error().Err(err).Str("conversation_id", conv.ID.String()).Msg("ingest attachments failed")
			s.internalError(c, err)
			return
		}
	}

	if len(grafanaTargets) > 0 {
		// Keep query fan-out bounded across routed panels and their inner
		// datasource queries. Save evidence in the same order as routing.
		type panelEvidence struct {
			value          *vision.Evidence
			source, reason string
		}
		evidences := make([]panelEvidence, len(grafanaTargets))
		sourceType := "grafana-mcp"
		if s.GrafanaMCP.UsesAnonymousTransport() {
			sourceType = "grafana-api"
		}
		timeout := 45 * time.Second
		parallelPanels := 2
		if len(grafanaTargets) > 12 && grafanaTargets[0].MiniDashboard != "" {
			timeout = 2 * time.Minute
			parallelPanels = 4
		}
		queryCtx, cancel := context.WithTimeout(ctx, timeout)
		queryTime := time.Now()
		var queries sync.WaitGroup
		workers := make(chan struct{}, parallelPanels)
		for i, target := range grafanaTargets {
			queries.Add(1)
			go func() {
				defer queries.Done()
				select {
				case workers <- struct{}{}:
					defer func() { <-workers }()
				case <-queryCtx.Done():
					evidences[i] = panelEvidence{source: target.URL, reason: "Grafana 取证超时"}
					return
				}
				evidence, source, _, err := s.GrafanaMCP.PanelEvidenceAt(queryCtx, target, grafanaWindow, queryTime)
				reason := ""
				if evidence != nil && target.MiniDashboard != "" {
					evidence.Notes = "mini Dashboard：" + target.MiniDashboard + "；" + evidence.Notes
				}
				if err != nil {
					s.Log.Warn().Err(err).Str("alias", target.Alias).Msg("Grafana MCP query failed")
					reason = "Grafana 取数失败，请核对服务连接和面板配置"
					if errors.Is(err, grafana.ErrDestinationNotAllowed) {
						reason = grafana.ErrDestinationNotAllowed.Error()
					}
					if errors.Is(err, grafana.ErrNoData) {
						reason = "Grafana 查询完成，但所选时段没有可用数据"
					}
				}
				evidences[i] = panelEvidence{value: evidence, source: source, reason: reason}
			}()
		}
		queries.Wait()
		cancel()
		for i, data := range evidences {
			record, err := s.Observations.SaveGrafanaEvidence(ctx, conv.ID, userMsg.ID, grafanaTargets[i].Alias, data.source, sourceType, data.value, data.reason)
			if err != nil {
				s.internalError(c, err)
				return
			}
			records = append(records, *record)
		}
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	emit := func(event string, data any) error {
		return writeSSE(c, event, data)
	}

	if len(records) > 0 {
		if err := emit("attachments", gin.H{"message_id": userMsg.ID, "attachments": toChatAttachments(records)}); err != nil {
			return
		}
	}

	var grafanaScope string
	if len(grafanaTargets) > 0 {
		grafanaScope = grafanaTargets[0].TroubleshootingScope
	}
	answer, streamErr := s.RAG.Stream(ctx, rag.Query{
		KnowledgeBaseID:             conv.KnowledgeBaseID,
		Question:                    question,
		History:                     toLLMMessages(history),
		Observations:                toObservations(records),
		HistoricalObservations:      historical,
		GrafanaTroubleshootingScope: grafanaScope,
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

// parseAttachments 把请求体里的附件转成观测证据输入。
func parseAttachments(payloads []attachmentPayload) ([]observation.Input, error) {
	if len(payloads) == 0 {
		return nil, nil
	}
	out := make([]observation.Input, 0, len(payloads))
	for _, item := range payloads {
		kind := strings.ToLower(strings.TrimSpace(item.Kind))
		if kind == "" {
			kind = model.AttachmentKindImage
		}
		input := observation.Input{
			Kind:      kind,
			Filename:  strings.TrimSpace(item.Filename),
			MimeType:  strings.TrimSpace(item.MediaType),
			SourceURL: strings.TrimSpace(item.URL),
		}
		if kind == model.AttachmentKindImage {
			raw := strings.TrimSpace(item.DataBase64)
			// 兼容前端直接粘贴 data URL 的情况。
			if idx := strings.Index(raw, "base64,"); idx >= 0 {
				raw = raw[idx+len("base64,"):]
			}
			if raw == "" {
				return nil, fmt.Errorf("attachment %q: data_base64 is required for image", input.Filename)
			}
			decoded, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				return nil, fmt.Errorf("attachment %q: invalid base64 payload", input.Filename)
			}
			input.Data = decoded
		}
		out = append(out, input)
	}
	return out, nil
}

// historicalObservations 取最近几条消息里附带过的证据，供多轮追问使用。
//
// 只保留最近 3 条带附件的历史消息，避免 prompt 无限增长。
func (s *Server) historicalObservations(ctx context.Context, history []model.Message) []rag.Observation {
	if s.Observations == nil || len(history) == 0 {
		return nil
	}

	ids := make([]uuid.UUID, 0, len(history))
	for i := len(history) - 1; i >= 0 && len(ids) < 6; i-- {
		if history[i].Role != model.RoleUser {
			continue
		}
		ids = append(ids, history[i].ID)
	}
	if len(ids) == 0 {
		return nil
	}

	loaded, err := s.Observations.Load(ctx, ids)
	if err != nil {
		s.Log.Warn().Err(err).Msg("load historical observations failed")
		return nil
	}

	out := make([]rag.Observation, 0, 4)
	withAttachments := 0
	// ids 是倒序（最新在前），这里按时间正序回填，prompt 可读性更好。
	for i := len(ids) - 1; i >= 0; i-- {
		if withAttachments >= 3 {
			break
		}
		records := loaded[ids[i]]
		if len(records) == 0 {
			continue
		}
		withAttachments++
		out = append(out, toObservations(records)...)
	}
	if len(out) > 6 {
		out = out[:6]
	}
	return out
}

func toObservations(records []observation.Record) []rag.Observation {
	if len(records) == 0 {
		return nil
	}
	out := make([]rag.Observation, 0, len(records))
	for _, r := range records {
		out = append(out, rag.Observation{
			AttachmentID: r.ID,
			Label:        r.Label,
			Kind:         r.Kind,
			SourceURL:    r.SourceURL,
			Status:       r.OCRStatus,
			Error:        r.OCRError,
			Evidence:     r.Evidence,
		})
	}
	return out
}

func toChatAttachments(records []observation.Record) []chat.Attachment {
	out := make([]chat.Attachment, 0, len(records))
	for _, r := range records {
		out = append(out, chat.Attachment{
			ID:        r.ID,
			Kind:      r.Kind,
			Label:     r.Label,
			Filename:  r.Filename,
			MimeType:  r.MimeType,
			SourceURL: r.SourceURL,
			OCRStatus: r.OCRStatus,
			OCRModel:  r.OCRModel,
			OCRError:  r.OCRError,
			Evidence:  r.Evidence,
			HasImage:  r.HasImage,
		})
	}
	return out
}

// attachmentContent 返回附件原图，供前端渲染缩略图与人工核对。
func (s *Server) attachmentContent(c *gin.Context) {
	attachmentID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	if s.Observations == nil {
		fail(c, http.StatusNotFound, CodeNotFound, "attachment not found")
		return
	}
	data, mimeType, err := s.Observations.Open(c.Request.Context(), attachmentID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, CodeNotFound, "attachment not found")
			return
		}
		s.internalError(c, err)
		return
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	c.Header("Cache-Control", "private, max-age=3600")
	c.Data(http.StatusOK, mimeType, data)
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
			AttachmentID: c.AttachmentID,
			SourceType:   c.SourceType,
			Label:        c.Label,
			Page:         c.Page,
			Snippet:      c.Snippet,
			Score:        c.Score,
		})
	}
	return out
}

func (s *Server) deleteChatSession(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	if err := s.Chat.DeleteSession(c.Request.Context(), currentUserID(c), id); err != nil {
		s.serviceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
