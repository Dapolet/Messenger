// Package storage wraps MinIO/S3 object storage with a minimal interface so
// callers can swap in a fake for tests. Keys are server-generated; no
// user-supplied URL or key ever reaches this layer (SSRF-safe by
// construction).
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/encrypt"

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
	// sse is the server-side encryption to request on every write, or nil when
	// none is configured. Held once here rather than re-derived per call so the
	// four write paths cannot drift apart, and so the mode that was in force at
	// startup is the mode every object is written with.
	sse encrypt.ServerSide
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
	sse, err := serverSide(cfg)
	if err != nil {
		return nil, err
	}
	b := &Bucket{client: client, core: core, name: cfg.Bucket, sse: sse}
	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("storage: bucket check: %w", err)
	}
	if !exists {
		if err := client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{Region: cfg.Region}); err != nil {
			return nil, fmt.Errorf("storage: make bucket: %w", err)
		}
	}
	slog.Info("storage: object store ready", "endpoint", cfg.Endpoint, "bucket", cfg.Bucket,
		"sse", cfg.SSEMode())
	return b, nil
}

// serverSide resolves the configured mode into the minio encrypt.ServerSide the
// write paths attach.
//
// SSE-S3 and SSE-KMS are both server-managed: the object store holds the key and
// the client never sees it. That is what makes this a contained change -- there is
// no key material in this process to provision, rotate or lose, and a stolen
// database dump does not help an attacker read the objects either. What it does
// protect is a stolen disk or a copied bucket.
//
// SSE-C is deliberately not supported: it would require the process to hold a
// 32-byte key, which puts the key in exactly the same backup as the metadata this
// is meant to protect.
func serverSide(cfg config.S3) (encrypt.ServerSide, error) {
	switch cfg.SSEMode() {
	case config.SSENone:
		return nil, nil
	case config.SSES3:
		return encrypt.NewSSE(), nil
	case config.SSEKMS:
		keyID := cfg.SSEKeyID()
		if keyID == "" {
			return nil, errors.New("storage: SSE mode kms requires a key id (BLOOM_S3_SSE_KMS_KEY_ID)")
		}
		return encrypt.NewSSEKMS(keyID, nil)
	default:
		// config.Load rejects an unknown mode, so this is unreachable through
		// normal construction. It is here because a zero-value Bucket built in a
		// test would otherwise silently write unencrypted.
		return nil, fmt.Errorf("storage: unknown SSE mode %q", cfg.SSEMode())
	}
}

// putOptions is the base write options every path starts from, so the content
// type and the SSE headers travel together and neither call site can set one
// without the other.
func (b *Bucket) putOptions(contentType string) minio.PutObjectOptions {
	return minio.PutObjectOptions{ContentType: contentType, ServerSideEncryption: b.sse}
}

func (b *Bucket) Put(ctx context.Context, key string, size int64, contentType string, body io.Reader) error {
	_, err := b.client.PutObject(ctx, b.name, key, body, size, b.putOptions(contentType))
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
//
// The SSE mode is declared here, at initiation, because for server-managed SSE
// that is where the encryption applies to the assembled object. Parts are sent
// without SSE headers (see UploadPart): S3 requires a part's SSE request to match
// the one the upload was initiated with, and omitting them entirely is what keeps
// that invariant true by construction rather than by remembering to stay in sync.
// Repeating identical headers is accepted by rustfs 1.0.0 (verified), but it would
// be one more place for the two declarations to drift apart.
func (b *Bucket) CreateMultipartUpload(ctx context.Context, key, contentType string) (string, error) {
	uploadID, err := b.core.NewMultipartUpload(ctx, b.name, key, b.putOptions(contentType))
	if err != nil {
		return "", fmt.Errorf("storage: init multipart %s: %w", key, err)
	}
	return uploadID, nil
}

// UploadPart streams one part (numbered from 1 for S3). MinIO returns an ETag
// the client echoes back at completion so identical part numbers can be
// re-uploaded safely (resume).
func (b *Bucket) UploadPart(ctx context.Context, key, uploadID string, partNumber int, size int64, body io.Reader) (string, error) {
	// No SSE on parts: the mode is declared once at initiation (see
	// CreateMultipartUpload), and a part must not disagree with it.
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
	// The SSE headers here must match the ones the upload was initiated with, so
	// they come from the same helper. contentType is empty because it was already
	// declared at initiation and is not re-sent.
	if _, err := b.core.CompleteMultipartUpload(ctx, b.name, key, uploadID, complete, b.putOptions("")); err != nil {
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
