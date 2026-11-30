package model

import "github.com/google/uuid"

// Conversation 是某个知识库下的聊天会话。
type Conversation struct {
	Base
	KnowledgeBaseID uuid.UUID `gorm:"type:uuid;index;not null" json:"knowledge_base_id"`
	UserID          uuid.UUID `gorm:"type:uuid;index;not null" json:"user_id"`
	Title           string    `gorm:"size:255" json:"title"`
}

func (Conversation) TableName() string { return "conversations" }

// Message 是会话中的一条消息。
type Message struct {
	Base
	ConversationID uuid.UUID `gorm:"type:uuid;index;not null" json:"conversation_id"`
	Role           string    `gorm:"size:32;not null" json:"role"`
	Content        string    `gorm:"type:text" json:"content"`
}

func (Message) TableName() string { return "messages" }

// MessageCitation 记录助手回答引用的文档片段。
type MessageCitation struct {
	Base
	MessageID    uuid.UUID `gorm:"type:uuid;index;not null" json:"message_id"`
	DocumentID   uuid.UUID `gorm:"type:uuid" json:"document_id"`
	ChunkID      uuid.UUID `gorm:"type:uuid" json:"chunk_id"`
	DocumentName string    `gorm:"size:512" json:"document_name"`
	Page         int       `gorm:"not null;default:0" json:"page"`
	Snippet      string    `gorm:"type:text" json:"snippet"`
	Score        float64   `gorm:"not null;default:0" json:"score"`
}

func (MessageCitation) TableName() string { return "message_citations" }
