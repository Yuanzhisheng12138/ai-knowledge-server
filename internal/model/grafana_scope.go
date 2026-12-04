package model

import "github.com/google/uuid"

type KnowledgeBaseGrafanaScope struct {
	ID              uuid.UUID `gorm:"primaryKey" json:"id"`
	KnowledgeBaseID uuid.UUID `json:"-"`
	DashboardURL    string    `json:"dashboard_url"`
}
