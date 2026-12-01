package model

import (
	"github.com/google/uuid"
)

// 附件类型。
const (
	AttachmentKindImage = "image"
	AttachmentKindLink  = "link"
)

// 附件视觉抽取状态。
const (
	OCRStatusPending = "pending"
	OCRStatusDone    = "done"
	OCRStatusFailed  = "failed"
	OCRStatusSkipped = "skipped"
)

// 引用来源类型。
const (
	CitationSourceDocument    = "document"
	CitationSourceObservation = "observation"
	CitationSourceLink        = "link"
)

// MessageAttachment 是用户消息附带的观测证据（监控截图或面板链接）。
type MessageAttachment struct {
	Base
	MessageID    uuid.UUID `gorm:"type:uuid;index;not null" json:"message_id"`
	Kind         string    `gorm:"size:32;not null;default:image" json:"kind"`
	Filename     string    `gorm:"size:512" json:"filename"`
	MimeType     string    `gorm:"size:128" json:"mime_type"`
	SizeBytes    int64     `gorm:"not null;default:0" json:"size_bytes"`
	StorageKey   string    `gorm:"size:1024" json:"storage_key"`
	SourceURL    string    `gorm:"size:2048" json:"source_url"`
	OCRModel     string    `gorm:"size:128" json:"ocr_model"`
	OCRStatus    string    `gorm:"size:32;not null;default:pending" json:"ocr_status"`
	OCRError     string    `gorm:"type:text" json:"ocr_error"`
	EvidenceJSON string    `gorm:"type:jsonb;not null;default:'{}'" json:"evidence_json"`
}

func (MessageAttachment) TableName() string { return "message_attachments" }
