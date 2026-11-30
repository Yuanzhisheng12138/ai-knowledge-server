// Package knowledge 实现知识库的增删改查与成员鉴权。
package knowledge

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var (
	// ErrNotFound 表示知识库不存在。
	ErrNotFound = errors.New("knowledge: base not found")
	// ErrForbidden 表示当前用户无权访问知识库。
	ErrForbidden = errors.New("knowledge: forbidden")
)

// DTO 是返回给 API 层的知识库视图。
type DTO struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	DocCount    int64     `json:"doc_count"`
	CreatedAt   time.Time `json:"created_at"`
}

// Service 提供知识库业务逻辑。
type Service struct {
	db *gorm.DB
}

// NewService 创建知识库服务。
func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

// List 返回用户拥有或参与的知识库。
func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]DTO, error) {
	var rows []DTO
	err := s.db.WithContext(ctx).
		Table("knowledge_bases").
		Select(`knowledge_bases.id,
		        knowledge_bases.name,
		        knowledge_bases.description,
		        knowledge_bases.created_at,
		        (SELECT count(*) FROM documents d WHERE d.knowledge_base_id = knowledge_bases.id) AS doc_count`).
		Where(`knowledge_bases.owner_id = ?
		       OR EXISTS (
		           SELECT 1 FROM knowledge_base_members m
		           WHERE m.knowledge_base_id = knowledge_bases.id AND m.user_id = ?
		       )`, userID, userID).
		Order("knowledge_bases.created_at DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if rows == nil {
		rows = []DTO{}
	}
	return rows, nil
}

// Create 创建知识库，并把创建者写入成员表。
func (s *Service) Create(ctx context.Context, ownerID uuid.UUID, name, description string) (*DTO, error) {
	kb := &model.KnowledgeBase{
		Name:        strings.TrimSpace(name),
		Description: strings.TrimSpace(description),
		OwnerID:     ownerID,
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(kb).Error; err != nil {
			return err
		}
		return tx.Create(&model.KnowledgeBaseMember{
			KnowledgeBaseID: kb.ID,
			UserID:          ownerID,
			Role:            "owner",
		}).Error
	})
	if err != nil {
		return nil, err
	}
	return &DTO{
		ID:          kb.ID,
		Name:        kb.Name,
		Description: kb.Description,
		DocCount:    0,
		CreatedAt:   kb.CreatedAt,
	}, nil
}

// Get 返回知识库详情。
func (s *Service) Get(ctx context.Context, userID, kbID uuid.UUID) (*DTO, error) {
	if err := s.Authorize(ctx, userID, kbID); err != nil {
		return nil, err
	}
	return s.getDTO(ctx, kbID)
}

func (s *Service) getDTO(ctx context.Context, kbID uuid.UUID) (*DTO, error) {
	var rows []DTO
	err := s.db.WithContext(ctx).
		Table("knowledge_bases").
		Select(`knowledge_bases.id,
		        knowledge_bases.name,
		        knowledge_bases.description,
		        knowledge_bases.created_at,
		        (SELECT count(*) FROM documents d WHERE d.knowledge_base_id = knowledge_bases.id) AS doc_count`).
		Where("knowledge_bases.id = ?", kbID).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	return &rows[0], nil
}

// Update 更新知识库基础信息，仅所有者可操作。
func (s *Service) Update(ctx context.Context, userID, kbID uuid.UUID, name, description string) (*DTO, error) {
	if err := s.AuthorizeOwner(ctx, userID, kbID); err != nil {
		return nil, err
	}
	updates := map[string]any{
		"name":        strings.TrimSpace(name),
		"description": strings.TrimSpace(description),
	}
	if err := s.db.WithContext(ctx).Model(&model.KnowledgeBase{}).
		Where("id = ?", kbID).Updates(updates).Error; err != nil {
		return nil, err
	}
	return s.getDTO(ctx, kbID)
}

// Delete 删除知识库，仅所有者可操作；关联数据由外键级联删除。
func (s *Service) Delete(ctx context.Context, userID, kbID uuid.UUID) error {
	if err := s.AuthorizeOwner(ctx, userID, kbID); err != nil {
		return err
	}
	res := s.db.WithContext(ctx).Where("id = ?", kbID).Delete(&model.KnowledgeBase{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// Authorize 校验用户对知识库的读权限（所有者或成员）。
func (s *Service) Authorize(ctx context.Context, userID, kbID uuid.UUID) error {
	var kb model.KnowledgeBase
	err := s.db.WithContext(ctx).Select("id", "owner_id").
		First(&kb, "id = ?", kbID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if kb.OwnerID == userID {
		return nil
	}

	var count int64
	if err := s.db.WithContext(ctx).Model(&model.KnowledgeBaseMember{}).
		Where("knowledge_base_id = ? AND user_id = ?", kbID, userID).
		Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return ErrForbidden
	}
	return nil
}

// AuthorizeOwner 校验用户是否为知识库所有者。
func (s *Service) AuthorizeOwner(ctx context.Context, userID, kbID uuid.UUID) error {
	var kb model.KnowledgeBase
	err := s.db.WithContext(ctx).Select("id", "owner_id").
		First(&kb, "id = ?", kbID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if kb.OwnerID != userID {
		return ErrForbidden
	}
	return nil
}
