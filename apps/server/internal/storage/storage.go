// Package storage wraps MinIO/S3 object storage with a minimal interface so
// callers can swap in a fake for tests. Keys are server-generated; no
// user-supplied URL or key ever reaches this layer (SSRF-safe by
// construction).
package storage

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"morse/server/internal/config"
)

// ObjectInfo is the subset of object metadata the files service needs.
type ObjectInfo struct {
	Size        int64
	ContentType string
}

// Objects is the storage contract used by the files service.
type Objects interface {
	Put(ctx context.Context, key string, size int64, contentType string, body io.Reader) error
	Open(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error)
	Remove(ctx context.Context, key string) error
}

// Bucket is a single S3 bucket backed by a minio client.
type Bucket struct {
	client *minio.Client
	name   string
}

// Open connects to S3-compatible storage and ensures the bucket exists.
func Open(ctx context.Context, cfg config.S3) (*Bucket, error) {
	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.UseSSL,
		Region: cfg.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("storage: client: %w", err)
	}
	b := &Bucket{client: client, name: cfg.Bucket}
	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("storage: bucket check: %w", err)
	}
	if !exists {
		if err := client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: cfg.Region}); err != nil {
			return nil, fmt.Errorf("storage: make bucket: %w", err)
		}
	}
	slog.Info("storage: object store ready", "endpoint", cfg.Endpoint, "bucket", cfg.Bucket)
	return b, nil
}

func (b *Bucket) Put(ctx context.Context, key string, size int64, contentType string, body io.Reader) error {
	_, err := b.client.PutObject(ctx, b.name, key, body, size,
		minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return fmt.Errorf("storage: put %s: %w", key, err)
	}
	return nil
}

func (b *Bucket) Open(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error) {
	obj, err := b.client.GetObject(ctx, b.name, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, ObjectInfo{}, fmt.Errorf("storage: get %s: %w", key, err)
	}
	st, err := obj.Stat()
	if err != nil {
		obj.Close()
		return nil, ObjectInfo{}, fmt.Errorf("storage: stat %s: %w", key, err)
	}
	return obj, ObjectInfo{Size: st.Size, ContentType: st.ContentType}, nil
}

func (b *Bucket) Remove(ctx context.Context, key string) error {
	err := b.client.RemoveObject(ctx, b.name, key, minio.RemoveObjectOptions{})
	if err != nil {
		return fmt.Errorf("storage: remove %s: %w", key, err)
	}
	return nil
}
