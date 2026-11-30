// Package document 负责文档上传、查询、删除等生命周期管理。
package document

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"path/filepath"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/storage"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var (
	// ErrNotFound 表示文档不存在。
	ErrNotFound = errors.New("document: not found")
	// ErrInvalidFile 表示文件名非法。
	ErrInvalidFile = errors.New("document: invalid file name")
	// ErrTooLarge 表示文件超过大小限制。
	ErrTooLarge = errors.New("document: file too large")
)

// DefaultMaxUploadBytes 是默认上传大小上限（100 MiB）。
const DefaultMaxUploadBytes int64 = 100 << 20

// Summary 是文档列表项。
type Summary struct {
	ID           uuid.UUID `json:"id"`
	Filename     string    `json:"filename"`
	SizeBytes    int64     `json:"size_bytes"`
	Status       string    `json:"status"`
	ErrorMessage string    `json:"error_message"`
	CreatedAt    time.Time `json:"created_at"`
}

// Detail 是文档详情。
type Detail struct {
	ID              uuid.UUID `json:"id"`
	KnowledgeBaseID uuid.UUID `json:"knowledge_base_id"`
	Filename        string    `json:"filename"`
	FileType        string    `json:"file_type"`
	SizeBytes       int64     `json:"size_bytes"`
	Status          string    `json:"status"`
	ErrorMessage    string    `json:"error_message"`
	PageCount       int       `json:"page_count"`
	ChunkCount      int       `json:"chunk_count"`
	CreatedAt       time.Time `json:"created_at"`
}

// Service 提供文档业务逻辑。
type Service struct {
	db             *gorm.DB
	store          storage.Store
	knowledge      *knowledge.Service
	maxUploadBytes int64
}

// NewService 创建文档服务。maxUploadBytes <= 0 表示不限制。
func NewService(db *gorm.DB, store storage.Store, kb *knowledge.Service, maxUploadBytes int64) *Service {
	return &Service{db: db, store: store, knowledge: kb, maxUploadBytes: maxUploadBytes}
}

// Upload 保存文件到对象存储，并创建文档与异步任务记录。
func (s *Service) Upload(ctx context.Context, userID, kbID uuid.UUID, filename string, size int64, r io.Reader) (*model.Document, error) {
	if err := s.knowledge.Authorize(ctx, userID, kbID); err != nil {
		return nil, err
	}
	if s.maxUploadBytes > 0 && size > s.maxUploadBytes {
		return nil, ErrTooLarge
	}

	name := filepath.Base(strings.TrimSpace(filename))
	if name == "" || name == "." || name == ".." || name == string(filepath.Separator) || name == "/" {
		return nil, ErrInvalidFile
	}

	docID := uuid.New()
	key := fmt.Sprintf("documents/%s/%s", docID, name)
	contentType := mime.TypeByExtension(filepath.Ext(name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	if err := s.store.Put(ctx, key, r, size, contentType); err != nil {
		return nil, err
	}

	doc := &model.Document{
		Base:            model.Base{ID: docID},
		KnowledgeBaseID: kbID,
		Filename:        name,
		FileType:        strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), "."),
		SizeBytes:       size,
		StorageKey:      key,
		Status:          model.DocumentStatusPending,
	}
	task := &model.DocumentTask{
		DocumentID:      docID,
		KnowledgeBaseID: kbID,
		Type:            model.TaskTypeIngest,
		Status:          model.TaskStatusPending,
		Payload:         "{}",
	}

	if err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(doc).Error; err != nil {
			return err
		}
		return tx.Create(task).Error
	}); err != nil {
		// 数据库失败时清理已写入的对象，避免孤儿文件。
		_ = s.store.Delete(ctx, key)
		return nil, err
	}
	return doc, nil
}

// List 返回知识库下的文档列表。
func (s *Service) List(ctx context.Context, userID, kbID uuid.UUID) ([]Summary, error) {
	if err := s.knowledge.Authorize(ctx, userID, kbID); err != nil {
		return nil, err
	}
	var docs []model.Document
	if err := s.db.WithContext(ctx).
		Where("knowledge_base_id = ?", kbID).
		Order("created_at DESC").
		Find(&docs).Error; err != nil {
		return nil, err
	}

	items := make([]Summary, 0, len(docs))
	for _, d := range docs {
		items = append(items, Summary{
			ID:           d.ID,
			Filename:     d.Filename,
			SizeBytes:    d.SizeBytes,
			Status:       d.Status,
			ErrorMessage: d.ErrorMessage,
			CreatedAt:    d.CreatedAt,
		})
	}
	return items, nil
}

// Get 返回文档详情。
func (s *Service) Get(ctx context.Context, userID, docID uuid.UUID) (*Detail, error) {
	doc, err := s.findRaw(ctx, docID)
	if err != nil {
		return nil, err
	}
	if err := s.knowledge.Authorize(ctx, userID, doc.KnowledgeBaseID); err != nil {
		return nil, err
	}
	return toDetail(doc), nil
}

// Delete 删除文档记录（关联 chunks/tasks 由外键级联）及存储对象。
func (s *Service) Delete(ctx context.Context, userID, docID uuid.UUID) error {
	doc, err := s.findRaw(ctx, docID)
	if err != nil {
		return err
	}
	if err := s.knowledge.Authorize(ctx, userID, doc.KnowledgeBaseID); err != nil {
		return err
	}

	if err := s.db.WithContext(ctx).Where("id = ?", docID).Delete(&model.Document{}).Error; err != nil {
		return err
	}
	if doc.StorageKey != "" {
		_ = s.store.Delete(ctx, doc.StorageKey)
	}
	return nil
}

// GetRaw 供 worker 使用，不做用户鉴权。
func (s *Service) GetRaw(ctx context.Context, docID uuid.UUID) (*model.Document, error) {
	return s.findRaw(ctx, docID)
}

func (s *Service) findRaw(ctx context.Context, docID uuid.UUID) (*model.Document, error) {
	var doc model.Document
	err := s.db.WithContext(ctx).First(&doc, "id = ?", docID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

func toDetail(d *model.Document) *Detail {
	return &Detail{
		ID:              d.ID,
		KnowledgeBaseID: d.KnowledgeBaseID,
		Filename:        d.Filename,
		FileType:        d.FileType,
		SizeBytes:       d.SizeBytes,
		Status:          d.Status,
		ErrorMessage:    d.ErrorMessage,
		PageCount:       d.PageCount,
		ChunkCount:      d.ChunkCount,
		CreatedAt:       d.CreatedAt,
	}
}
