package model

import "github.com/google/uuid"

type GrafanaMiniPanel struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

// KnowledgeBaseGrafanaMiniDashboard is selected and saved as one group.
type KnowledgeBaseGrafanaMiniDashboard struct {
	ID              uuid.UUID          `gorm:"primaryKey" json:"id"`
	KnowledgeBaseID uuid.UUID          `json:"-"`
	Name            string             `json:"name"`
	DashboardURL    string             `json:"dashboard_url"`
	Panels          []GrafanaMiniPanel `gorm:"serializer:json;type:jsonb" json:"panels"`
	Keywords        []string           `gorm:"serializer:json;type:jsonb" json:"keywords"`
}
