package model

import "github.com/google/uuid"

// KnowledgeBase 知识库，归属于某个用户，可邀请成员。
type KnowledgeBase struct {
	Base
	Name        string    `gorm:"size:200;not null" json:"name"`
	Description string    `gorm:"type:text" json:"description"`
	OwnerID     uuid.UUID `gorm:"type:uuid;index;not null" json:"owner_id"`
}

func (KnowledgeBase) TableName() string { return "knowledge_bases" }

// KnowledgeBaseMember 知识库成员关系。
type KnowledgeBaseMember struct {
	Base
	KnowledgeBaseID uuid.UUID `gorm:"type:uuid;uniqueIndex:idx_kb_member;not null" json:"knowledge_base_id"`
	UserID          uuid.UUID `gorm:"type:uuid;uniqueIndex:idx_kb_member;index;not null" json:"user_id"`
	Role            string    `gorm:"size:32;not null;default:member" json:"role"`
}

func (KnowledgeBaseMember) TableName() string { return "knowledge_base_members" }
