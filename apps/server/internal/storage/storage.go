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

	"bloom/server/internal/config"
)

// ObjectInfo is the subset of object metadata the files service needs.
type ObjectInfo struct {
	Size        int64
	ContentType string
}

// MultipartPart records one uploaded part for completion: S3 concatenates
// parts in PartNumber order using each part's ETag.
type MultipartPart struct {
	Number int
	ETag   string
}

// Objects is the storage contract used by the files service. Beyond whole
// object Put/Open/Remove it exposes S3-style multipart upload for resumable
// chunked uploads: CreateMultipartUpload hands back an upload id, parts are
// uploaded independently, completion concatenates them into the final object.
type Objects interface {
	Put(ctx context.Context, key string, size int64, contentType string, body io.Reader) error
	Open(ctx context.Context, key string) (io.ReadCloser, ObjectInfo, error)
	Remove(ctx context.Context, key string) error
	CreateMultipartUpload(ctx context.Context, key, contentType string) (uploadID string, err error)
	UploadPart(ctx context.Context, key, uploadID string, partNumber int, size int64, body io.Reader) (etag string, err error)
	CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []MultipartPart) error
	AbortMultipartUpload(ctx context.Context, key, uploadID string) error
}

// Bucket is a single S3 bucket backed by a minio client.
type Bucket struct {
	client *minio.Client
	core   *minio.Core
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
	coreOpts := &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.UseSSL,
		Region: cfg.Region,
	}
	core, err := minio.NewCore(cfg.Endpoint, coreOpts)
	if err != nil {
		return nil, fmt.Errorf("storage: core client: %w", err)
	}
	b := &Bucket{client: client, core: core, name: cfg.Bucket}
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

// CreateMultipartUpload begins a resumable multipart upload and returns the
// S3 upload id used to address parts.
func (b *Bucket) CreateMultipartUpload(ctx context.Context, key, contentType string) (string, error) {
	uploadID, err := b.core.NewMultipartUpload(ctx, b.name, key, minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return "", fmt.Errorf("storage: init multipart %s: %w", key, err)
	}
	return uploadID, nil
}

// UploadPart streams one part (numbered from 1 for S3). MinIO returns an ETag
// the client echoes back at completion so identical part numbers can be
// re-uploaded safely (resume).
func (b *Bucket) UploadPart(ctx context.Context, key, uploadID string, partNumber int, size int64, body io.Reader) (string, error) {
	part, err := b.core.PutObjectPart(ctx, b.name, key, uploadID, partNumber, body, size, minio.PutObjectPartOptions{})
	if err != nil {
		return "", fmt.Errorf("storage: put part %d of %s: %w", partNumber, key, err)
	}
	return part.ETag, nil
}

// CompleteMultipartUpload concatenates the uploaded parts into the final
// object, ordered by part number.
func (b *Bucket) CompleteMultipartUpload(ctx context.Context, key, uploadID string, parts []MultipartPart) error {
	complete := make([]minio.CompletePart, 0, len(parts))
	for _, p := range parts {
		complete = append(complete, minio.CompletePart{PartNumber: p.Number, ETag: p.ETag})
	}
	if _, err := b.core.CompleteMultipartUpload(ctx, b.name, key, uploadID, complete, minio.PutObjectOptions{}); err != nil {
		return fmt.Errorf("storage: complete multipart %s: %w", key, err)
	}
	return nil
}

// AbortMultipartUpload discards an incomplete multipart upload and any parts
// already stored for it.
func (b *Bucket) AbortMultipartUpload(ctx context.Context, key, uploadID string) error {
	if err := b.core.AbortMultipartUpload(ctx, b.name, key, uploadID); err != nil {
		return fmt.Errorf("storage: abort multipart %s: %w", key, err)
	}
	return nil
}
