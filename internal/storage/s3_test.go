package storage

import (
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

func TestNewS3AcceptsEndpointWithScheme(t *testing.T) {
	endpoints := []string{
		"minio:9000",
		"http://minio:9000",
		"https://minio:9000",
		"http://minio:9000/",
	}
	for _, endpoint := range endpoints {
		t.Run(endpoint, func(t *testing.T) {
			_, err := NewS3(config.S3Config{
				Endpoint:  endpoint,
				Bucket:    "bucket",
				AccessKey: "access",
				SecretKey: "secret",
			})
			if err != nil {
				t.Fatalf("NewS3(%q): %v", endpoint, err)
			}
		})
	}
}

func TestNewS3RejectsInvalidEndpoint(t *testing.T) {
	_, err := NewS3(config.S3Config{
		Endpoint: "ftp://minio:9000",
		Bucket:   "bucket",
	})
	if err == nil {
		t.Fatal("expected error for unsupported scheme")
	}
}
