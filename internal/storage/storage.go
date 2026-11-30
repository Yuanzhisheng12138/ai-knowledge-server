// Package storage 抽象对象存储，支持 S3 兼容服务与本地目录回退。
package storage

import (
	"context"
	"fmt"
	"io"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/rs/zerolog"
)

// Store 是文档二进制内容的存储接口。
type Store interface {
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}

// BucketEnsurer 是可选能力：确保底层存储的容器（S3 桶）存在。
// 调用方应在启动阶段调用一次；本地存储不实现该接口。
type BucketEnsurer interface {
	// EnsureBucket 幂等地确保桶存在。任何失败都只记录告警，不返回错误，
	// 以免存储侧抖动或权限不足阻断服务启动。
	EnsureBucket(ctx context.Context, log zerolog.Logger)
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
