package model

import "github.com/google/uuid"

type KnowledgeBaseGrafanaTarget struct {
	KnowledgeBaseID  uuid.UUID `gorm:"primaryKey"`
	Alias            string    `gorm:"primaryKey"`
	URL              string
	QueryIndex       int
	QuestionKeywords []string `gorm:"serializer:json;type:jsonb;not null;default:[]"`
}
