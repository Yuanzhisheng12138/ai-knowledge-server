package storage

import (
	"context"
	"fmt"
	"io"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/rs/zerolog"
)

// S3Store 使用 MinIO 客户端访问任意 S3 兼容对象存储。
type S3Store struct {
	client           *minio.Client
	bucket           string
	region           string
	autoCreateBucket bool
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
	return &S3Store{
		client:           client,
		bucket:           cfg.Bucket,
		region:           cfg.Region,
		autoCreateBucket: cfg.AutoCreateBucket,
	}, nil
}

// EnsureBucket 幂等地确保桶存在：先 BucketExists，不存在再 MakeBucket。
//
// 失败一律只告警：
//   - BucketExists 失败（端点不可达、凭据错误等）时继续启动，把真实错误留给后续读写暴露；
//   - MakeBucket 失败（云端桶通常不允许 CreateBucket）时继续启动，桶可能已由 IaC 建好。
//
// auto_create_bucket=false 时直接跳过。
func (s *S3Store) EnsureBucket(ctx context.Context, log zerolog.Logger) {
	if !s.autoCreateBucket {
		return
	}

	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		log.Warn().
			Err(err).
			Str("bucket", s.bucket).
			Msg("s3 bucket existence check failed, continuing startup; verify S3_ENDPOINT/credentials")
		return
	}
	if exists {
		log.Debug().Str("bucket", s.bucket).Msg("s3 bucket already exists")
		return
	}

	if err := s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{Region: s.region}); err != nil {
		log.Warn().
			Err(err).
			Str("bucket", s.bucket).
			Msg("s3 bucket auto-create failed (missing CreateBucket permission?), continuing startup; create it with `mc mb` if uploads fail")
		return
	}
	log.Info().Str("bucket", s.bucket).Msg("s3 bucket created")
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
