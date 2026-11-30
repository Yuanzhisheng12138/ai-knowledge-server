package model

import (
	"github.com/google/uuid"
	"github.com/pgvector/pgvector-go"
)

// Document 是知识库中的一份原始文档。
type Document struct {
	Base
	KnowledgeBaseID uuid.UUID `gorm:"type:uuid;index;not null" json:"knowledge_base_id"`
	Filename        string    `gorm:"size:512;not null" json:"filename"`
	FileType        string    `gorm:"size:64" json:"file_type"`
	SizeBytes       int64     `gorm:"not null;default:0" json:"size_bytes"`
	StorageKey      string    `gorm:"size:1024" json:"-"`
	Status          string    `gorm:"size:32;index;not null;default:pending" json:"status"`
	ErrorMessage    string    `gorm:"type:text" json:"error_message"`
	PageCount       int       `gorm:"not null;default:0" json:"page_count"`
	ChunkCount      int       `gorm:"not null;default:0" json:"chunk_count"`
}

func (Document) TableName() string { return "documents" }

// DocumentChunk 是切分后的文本块及其向量。
// 向量维度必须与 EMBEDDING_DIM 及迁移中的 vector(N) 一致。
type DocumentChunk struct {
	ID              uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	DocumentID      uuid.UUID `gorm:"type:uuid;index;not null" json:"document_id"`
	KnowledgeBaseID uuid.UUID `gorm:"type:uuid;index;not null" json:"knowledge_base_id"`
	ChunkIndex      int       `gorm:"not null" json:"chunk_index"`
	Content         string    `gorm:"type:text;not null" json:"content"`
	Page            int       `gorm:"not null;default:0" json:"page"`
	TokenCount      int       `gorm:"not null;default:0" json:"token_count"`
	// 向量来源元数据，便于换模型后定位需要重新向量化的数据。
	EmbeddingModel     string          `gorm:"size:128;not null;default:''" json:"embedding_model"`
	EmbeddingVersion   string          `gorm:"size:64;not null;default:''" json:"embedding_version"`
	EmbeddingDimension int             `gorm:"not null;default:0" json:"embedding_dimension"`
	Embedding          pgvector.Vector `gorm:"type:vector(1024)" json:"-"`
}

func (DocumentChunk) TableName() string { return "document_chunks" }

// DocumentTask 是文档处理异步任务，worker 轮询执行。
type DocumentTask struct {
	Base
	DocumentID      uuid.UUID `gorm:"type:uuid;index;not null" json:"document_id"`
	KnowledgeBaseID uuid.UUID `gorm:"type:uuid;index;not null" json:"knowledge_base_id"`
	Type            string    `gorm:"size:32;index;not null" json:"type"`
	Status          string    `gorm:"size:32;index;not null;default:pending" json:"status"`
	Attempts        int       `gorm:"not null;default:0" json:"attempts"`
	ErrorMessage    string    `gorm:"type:text" json:"error_message"`
	Payload         string    `gorm:"type:jsonb;default:'{}'" json:"payload"`
}

func (DocumentTask) TableName() string { return "document_tasks" }
