// Package storage 抽象对象存储，支持 S3 兼容服务与本地目录回退。
package storage

import (
	"context"
	"fmt"
	"io"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

// Store 是文档二进制内容的存储接口。
type Store interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

// New 根据配置创建存储实现：S3 未配置时回退到本地目录。
func New(cfg config.S3Config, localDir string) (Store, error) {
	if cfg.Configured() {
		return NewS3(cfg)
	}
	if localDir == "" {
		localDir = "data"
	}
	return NewLocal(localDir)
}

func notConfigured(name string) error {
	return fmt.Errorf("storage: %s is not configured", name)
}
