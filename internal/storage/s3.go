package storage

import (
	"context"
	"fmt"
	"io"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Store 使用 MinIO 客户端访问任意 S3 兼容对象存储。
type S3Store struct {
	client *minio.Client
	bucket string
}

// NewS3 创建 S3 存储客户端。
// endpoint 会先被规范化为 host[:port]（接受带 http/https scheme 的写法）。
func NewS3(cfg config.S3Config) (*S3Store, error) {
	if cfg.Bucket == "" {
		return nil, notConfigured("S3_BUCKET")
	}

	endpoint, secure, err := cfg.NormalizeEndpoint()
	if err != nil {
		return nil, fmt.Errorf("storage: invalid S3_ENDPOINT: %w", err)
	}

	client, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: secure,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("storage: create s3 client: %w", err)
	}
	return &S3Store{client: client, bucket: cfg.Bucket}, nil
}

func (s *S3Store) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{
		ContentType: contentType,
	})
	if err != nil {
		return fmt.Errorf("storage: s3 put %s: %w", key, err)
	}
	return nil
}

func (s *S3Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("storage: s3 get %s: %w", key, err)
	}
	// 触发一次 Stat 以便尽早发现对象不存在。
	if _, err := obj.Stat(); err != nil {
		_ = obj.Close()
		return nil, fmt.Errorf("storage: s3 stat %s: %w", key, err)
	}
	return obj, nil
}

func (s *S3Store) Delete(ctx context.Context, key string) error {
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("storage: s3 delete %s: %w", key, err)
	}
	return nil
}
