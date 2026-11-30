package db

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"gorm.io/gorm"
)

var vectorTypePattern = regexp.MustCompile(`^vector\((\d+)\)$`)

// EmbeddingColumnDimension 返回 document_chunks.embedding 的实际维度。
// 返回 0 表示列不存在或不是带维度的 vector(N)（例如迁移尚未执行）。
func EmbeddingColumnDimension(ctx context.Context, gormDB *gorm.DB) (int, error) {
	if gormDB == nil {
		return 0, fmt.Errorf("db: nil connection")
	}

	var columnType *string
	err := gormDB.WithContext(ctx).Raw(`
SELECT format_type(atttypid, atttypmod)
FROM pg_attribute
WHERE attrelid = 'document_chunks'::regclass
  AND attname = 'embedding'
  AND NOT attisdropped`).Scan(&columnType).Error
	if err != nil {
		return 0, fmt.Errorf("db: inspect document_chunks.embedding: %w", err)
	}
	if columnType == nil {
		return 0, nil
	}
	return ParseVectorDimension(*columnType), nil
}

// ParseVectorDimension 从 "vector(1024)" 中解析维度；无法识别时返回 0。
func ParseVectorDimension(columnType string) int {
	matches := vectorTypePattern.FindStringSubmatch(columnType)
	if len(matches) != 2 {
		return 0
	}
	dim, err := strconv.Atoi(matches[1])
	if err != nil || dim <= 0 {
		return 0
	}
	return dim
}
