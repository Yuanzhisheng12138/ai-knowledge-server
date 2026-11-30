package model

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Base 是所有业务实体的公共字段。ID 在应用层生成，避免依赖数据库扩展。
type Base struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// BeforeCreate 为未设置 ID 的实体生成 UUID。
func (b *Base) BeforeCreate(*gorm.DB) error {
	if b.ID == uuid.Nil {
		b.ID = uuid.New()
	}
	return nil
}

// 文档状态枚举：pending -> parsing -> chunking -> embedding -> ready / failed
const (
	DocumentStatusPending   = "pending"
	DocumentStatusParsing   = "parsing"
	DocumentStatusChunking  = "chunking"
	DocumentStatusEmbedding = "embedding"
	DocumentStatusReady     = "ready"
	DocumentStatusFailed    = "failed"
)

// 异步任务状态
const (
	TaskStatusPending    = "pending"
	TaskStatusProcessing = "processing"
	TaskStatusDone       = "done"
	TaskStatusFailed     = "failed"
)

// 任务类型
const (
	TaskTypeIngest = "ingest"
)

// 会话角色
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)
