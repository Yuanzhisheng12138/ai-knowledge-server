// Package chat 负责会话与消息持久化。
package chat

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/observation"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrNotFound 表示会话不存在或不属于当前用户。
var ErrNotFound = errors.New("chat: session not found")

// Session 是会话视图。
type Session struct {
	ID              uuid.UUID `json:"id"`
	KnowledgeBaseID uuid.UUID `json:"knowledge_base_id"`
	Title           string    `json:"title"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// Citation 是消息引用的来源。
type Citation struct {
	DocumentID   uuid.UUID  `json:"document_id"`
	DocumentName string     `json:"document_name"`
	ChunkID      uuid.UUID  `json:"chunk_id"`
	AttachmentID *uuid.UUID `json:"attachment_id,omitempty"`
	// SourceType 为 document / observation / link。
	SourceType string `json:"source_type"`
	Label      string `json:"label,omitempty"`
	// Page 为 1 基页码；无页码信息时为 nil（JSON null）。
	Page    *int    `json:"page"`
	Snippet string  `json:"snippet"`
	Score   float64 `json:"score"`
}

// Attachment 是消息附带的观测证据视图。
type Attachment struct {
	ID        uuid.UUID        `json:"id"`
	Kind      string           `json:"kind"`
	Label     string           `json:"label"`
	Filename  string           `json:"filename"`
	MimeType  string           `json:"mime_type"`
	SourceURL string           `json:"source_url"`
	OCRStatus string           `json:"ocr_status"`
	OCRModel  string           `json:"ocr_model"`
	OCRError  string           `json:"ocr_error"`
	Evidence  *vision.Evidence `json:"evidence"`
	// HasImage 为 true 表示可通过 GET /api/v1/attachments/{id}/content 取回原图。
	HasImage bool `json:"has_image"`
}

// Message 是消息视图。
type Message struct {
	ID          uuid.UUID    `json:"id"`
	Role        string       `json:"role"`
	Content     string       `json:"content"`
	Citations   []Citation   `json:"citations"`
	Attachments []Attachment `json:"attachments"`
	CreatedAt   time.Time    `json:"created_at"`
}

// Service 提供会话与消息业务逻辑。
type Service struct {
	db  *gorm.DB
	kb  *knowledge.Service
	obs *observation.Service
}

// NewService 创建聊天服务。obs 可为 nil（不启用观测证据）。
func NewService(db *gorm.DB, kb *knowledge.Service, obs *observation.Service) *Service {
	return &Service{db: db, kb: kb, obs: obs}
}

// CreateSession 在知识库下创建会话。
func (s *Service) CreateSession(ctx context.Context, userID, kbID uuid.UUID, title string) (*Session, error) {
	if err := s.kb.Authorize(ctx, userID, kbID); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "新会话"
	}
	conv := &model.Conversation{
		KnowledgeBaseID: kbID,
		UserID:          userID,
		Title:           title,
	}
	if err := s.db.WithContext(ctx).Create(conv).Error; err != nil {
		return nil, err
	}
	return toSession(conv), nil
}

// ListSessions 返回用户会话；kbID 为零值时返回全部。
func (s *Service) ListSessions(ctx context.Context, userID, kbID uuid.UUID) ([]Session, error) {
	query := s.db.WithContext(ctx).Where("user_id = ?", userID)
	if kbID != uuid.Nil {
		query = query.Where("knowledge_base_id = ?", kbID)
	}
	var convs []model.Conversation
	if err := query.Order("created_at DESC").Find(&convs).Error; err != nil {
		return nil, err
	}
	items := make([]Session, 0, len(convs))
	for i := range convs {
		items = append(items, *toSession(&convs[i]))
	}
	return items, nil
}

// GetSession 返回属于当前用户的会话。
func (s *Service) GetSession(ctx context.Context, userID, convID uuid.UUID) (*model.Conversation, error) {
	var conv model.Conversation
	err := s.db.WithContext(ctx).
		First(&conv, "id = ? AND user_id = ?", convID, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &conv, nil
}

// DeleteSession 只删除当前用户自己的会话，关联消息、引用和附件记录由外键级联删除。
func (s *Service) DeleteSession(ctx context.Context, userID, convID uuid.UUID) error {
	var keys []string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var conv model.Conversation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&conv, "id = ? AND user_id = ?", convID, userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNotFound
			}
			return err
		}
		if err := tx.Raw(`SELECT a.storage_key FROM message_attachments a
            JOIN messages m ON m.id=a.message_id WHERE m.conversation_id=? AND a.storage_key<>''`, convID).Scan(&keys).Error; err != nil {
			return err
		}
		return tx.Delete(&conv).Error
	})
	if err != nil {
		return err
	}
	if s.obs != nil {
		s.obs.DeleteStoredImages(ctx, keys)
	}
	return nil
}

// Messages 返回会话消息及引用。
func (s *Service) Messages(ctx context.Context, userID, convID uuid.UUID) ([]Message, error) {
	if _, err := s.GetSession(ctx, userID, convID); err != nil {
		return nil, err
	}
	var rows []model.Message
	if err := s.db.WithContext(ctx).
		Where("conversation_id = ?", convID).
		Order("created_at ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}

	citations, err := s.loadCitations(ctx, rows)
	if err != nil {
		return nil, err
	}
	attachments, err := s.loadAttachments(ctx, rows)
	if err != nil {
		return nil, err
	}

	items := make([]Message, 0, len(rows))
	for _, m := range rows {
		items = append(items, Message{
			ID:          m.ID,
			Role:        m.Role,
			Content:     m.Content,
			Citations:   citations[m.ID],
			Attachments: attachments[m.ID],
			CreatedAt:   m.CreatedAt,
		})
	}
	return items, nil
}

// AddMessage 写入一条消息。
func (s *Service) AddMessage(ctx context.Context, convID uuid.UUID, role, content string) (*model.Message, error) {
	msg := &model.Message{ConversationID: convID, Role: role, Content: content}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(msg).Error; err != nil {
			return err
		}
		return tx.Model(&model.Conversation{}).
			Where("id = ?", convID).
			Update("updated_at", time.Now()).Error
	})
	if err != nil {
		return nil, err
	}
	return msg, nil
}

// AddAssistantMessage 写入助手消息及其引用。
func (s *Service) AddAssistantMessage(ctx context.Context, convID uuid.UUID, content string, citations []Citation) (*model.Message, error) {
	msg := &model.Message{ConversationID: convID, Role: model.RoleAssistant, Content: content}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(msg).Error; err != nil {
			return err
		}
		for _, c := range citations {
			sourceType := c.SourceType
			if sourceType == "" {
				sourceType = model.CitationSourceDocument
			}
			row := &model.MessageCitation{
				MessageID:    msg.ID,
				DocumentID:   c.DocumentID,
				ChunkID:      c.ChunkID,
				AttachmentID: c.AttachmentID,
				SourceType:   sourceType,
				Label:        c.Label,
				DocumentName: c.DocumentName,
				Page:         pageValue(c.Page),
				Snippet:      c.Snippet,
				Score:        c.Score,
			}
			if err := tx.Create(row).Error; err != nil {
				return err
			}
		}
		return tx.Model(&model.Conversation{}).
			Where("id = ?", convID).
			Update("updated_at", time.Now()).Error
	})
	if err != nil {
		return nil, err
	}
	return msg, nil
}

// History 返回最近 limit 条消息，按时间升序。
func (s *Service) History(ctx context.Context, convID uuid.UUID, limit int) ([]model.Message, error) {
	if limit <= 0 {
		limit = 10
	}
	var rows []model.Message
	if err := s.db.WithContext(ctx).
		Where("conversation_id = ?", convID).
		Order("created_at DESC").
		Limit(limit).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows, nil
}

func (s *Service) loadCitations(ctx context.Context, messages []model.Message) (map[uuid.UUID][]Citation, error) {
	out := make(map[uuid.UUID][]Citation, len(messages))
	if len(messages) == 0 {
		return out, nil
	}
	ids := make([]uuid.UUID, 0, len(messages))
	for _, m := range messages {
		out[m.ID] = []Citation{}
		ids = append(ids, m.ID)
	}

	var rows []model.MessageCitation
	if err := s.db.WithContext(ctx).
		Where("message_id IN ?", ids).
		Order("created_at ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, c := range rows {
		out[c.MessageID] = append(out[c.MessageID], Citation{
			DocumentID:   c.DocumentID,
			DocumentName: c.DocumentName,
			ChunkID:      c.ChunkID,
			AttachmentID: c.AttachmentID,
			SourceType:   citationSourceType(c.SourceType),
			Label:        c.Label,
			Page:         pagePtr(c.Page),
			Snippet:      c.Snippet,
			Score:        c.Score,
		})
	}
	return out, nil
}

// loadAttachments 加载消息附带的观测证据。未启用观测证据时返回空映射。
func (s *Service) loadAttachments(ctx context.Context, messages []model.Message) (map[uuid.UUID][]Attachment, error) {
	out := make(map[uuid.UUID][]Attachment, len(messages))
	for _, m := range messages {
		out[m.ID] = []Attachment{}
	}
	if s.obs == nil || len(messages) == 0 {
		return out, nil
	}

	ids := make([]uuid.UUID, 0, len(messages))
	for _, m := range messages {
		ids = append(ids, m.ID)
	}
	records, err := s.obs.Load(ctx, ids)
	if err != nil {
		return nil, err
	}
	for messageID, items := range records {
		views := make([]Attachment, 0, len(items))
		for _, item := range items {
			views = append(views, Attachment{
				ID:        item.ID,
				Kind:      item.Kind,
				Label:     item.Label,
				Filename:  item.Filename,
				MimeType:  item.MimeType,
				SourceURL: item.SourceURL,
				OCRStatus: item.OCRStatus,
				OCRModel:  item.OCRModel,
				OCRError:  item.OCRError,
				Evidence:  item.Evidence,
				HasImage:  item.HasImage,
			})
		}
		out[messageID] = views
	}
	return out, nil
}

func citationSourceType(value string) string {
	if value == "" {
		return model.CitationSourceDocument
	}
	return value
}

// pagePtr 把数据库中的 0（无页码）转换为 nil，其余页码保持 1 基。
func pagePtr(page int) *int {
	if page <= 0 {
		return nil
	}
	return &page
}

// pageValue 把 nil 页码存为数据库中的 0（无页码）。
func pageValue(page *int) int {
	if page == nil || *page <= 0 {
		return 0
	}
	return *page
}

func toSession(c *model.Conversation) *Session {
	return &Session{
		ID:              c.ID,
		KnowledgeBaseID: c.KnowledgeBaseID,
		Title:           c.Title,
		CreatedAt:       c.CreatedAt,
		UpdatedAt:       c.UpdatedAt,
	}
}
