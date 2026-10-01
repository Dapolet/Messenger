//go:build integration

package integration

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"bloom/server/internal/config"
	"bloom/server/internal/storage"
)

// TestSSEIsVisibleOnTheStoredObject is the check the unit tests cannot make: that
// a configured mode actually reaches the object store and the store accepts it.
//
// The unit tests assert on the headers this SDK assembles, which proves nothing
// about the far end. A store that rejects the request would make every upload
// fail, and a store that accepts but ignores it would leave objects unencrypted
// while the configuration claims otherwise — the second is worse, and only a real
// round trip distinguishes them.
func TestSSEIsVisibleOnTheStoredObject(t *testing.T) {
	ctx := context.Background()
	base := config.S3{
		Endpoint:  envOr("BLOOM_S3_ENDPOINT", "localhost:9000"),
		AccessKey: envOr("BLOOM_S3_ACCESS_KEY", "minioadmin"),
		SecretKey: envOr("BLOOM_S3_SECRET_KEY", "minioadmin"),
		Bucket:    "bloom-media",
		Region:    "us-east-1",
	}

	probe, err := minio.New(base.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(base.AccessKey, base.SecretKey, ""),
		Secure: base.UseSSL,
		Region: base.Region,
	})
	if err != nil {
		t.Fatalf("probe client: %v", err)
	}

	for _, mode := range []config.SSE{config.SSENone, config.SSES3} {
		t.Run(string(mode)+"_mode", func(t *testing.T) {
			cfg := base.WithServerSideEncryption(mode, "")
			bucket, err := storage.Open(ctx, cfg)
			if err != nil {
				t.Fatalf("storage.Open(%q): %v", mode, err)
			}

			key := "sse-probe/" + string(mode)
			const body = "hello"
			if err := bucket.Put(ctx, key, int64(len(body)), "text/plain", bytes.NewReader([]byte(body))); err != nil {
				t.Fatalf("Put with mode %q: %v", mode, err)
			}

			// Read the metadata back through an independent client, so what is
			// checked is what the store recorded rather than what we sent. Logging
			// it is not enough: a store that accepted the request and ignored the
			// header would look identical from the caller's side, and that is the
			// failure this test exists to catch.
			st, err := probe.StatObject(ctx, cfg.Bucket, key, minio.StatObjectOptions{})
			if err != nil {
				t.Fatalf("StatObject: %v", err)
			}
			assertRecordedSSE(t, st.Metadata, mode)

			// The object must read back byte-identical: encryption at rest that
			// corrupted the body would be worse than no encryption at all.
			if got := readBack(t, probe, cfg.Bucket, key); got != body {
				t.Errorf("body = %q, want %q", got, body)
			}
		})
	}
}

// TestSSEOnMultipartUpload is the case the single-shot Put cannot cover, and the
// one most likely to be wrong.
//
// For server-managed SSE the encryption is declared when the multipart upload is
// initiated, and a part that disagrees with that declaration is rejected. So there
// are two ways to get this wrong and neither is visible from the caller:
//
//   - the assembled object is written unencrypted while the configuration claims
//     otherwise, because nothing declared SSE on the upload;
//   - a part declares SSE that conflicts with initiation and is rejected, breaking
//     chunked attachments only while SSE is switched on.
//
// Neither shows up in a unit test that only inspects the options struct. This also
// pins the current (correct) choice of *not* repeating the header on parts: rustfs
// 1.0.0 accepts identical per-part headers, so that variant would also pass here,
// which is why the check is on the recorded result rather than on which requests
// succeed.
func TestSSEOnMultipartUpload(t *testing.T) {
	ctx := context.Background()
	base := config.S3{
		Endpoint:  envOr("BLOOM_S3_ENDPOINT", "localhost:9000"),
		AccessKey: envOr("BLOOM_S3_ACCESS_KEY", "minioadmin"),
		SecretKey: envOr("BLOOM_S3_SECRET_KEY", "minioadmin"),
		Bucket:    "bloom-media",
		Region:    "us-east-1",
	}

	probe, err := minio.New(base.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(base.AccessKey, base.SecretKey, ""),
		Secure: base.UseSSL,
		Region: base.Region,
	})
	if err != nil {
		t.Fatalf("probe client: %v", err)
	}

	for _, mode := range []config.SSE{config.SSENone, config.SSES3} {
		t.Run(string(mode)+"_mode", func(t *testing.T) {
			cfg := base.WithServerSideEncryption(mode, "")
			bucket, err := storage.Open(ctx, cfg)
			if err != nil {
				t.Fatalf("storage.Open(%q): %v", mode, err)
			}

			// Two parts, deliberately: the second is where a per-part encryption
			// request is rejected, so a one-part upload would pass regardless.
			// The first must clear S3's 5 MiB minimum for a non-final part, so
			// this is a real multipart upload and not a disguised single Put.
			const chunk = "x"
			parts := []string{
				strings.Repeat(chunk, 6<<20), // ~6MB
				strings.Repeat(chunk, 1<<20), // ~1MB (last part allowed small)
			}
			key := "sse-probe/multipart-" + string(mode)

			uploadID, err := bucket.CreateMultipartUpload(ctx, key, "text/plain")
			if err != nil {
				t.Fatalf("CreateMultipartUpload with mode %q: %v", mode, err)
			}
			t.Cleanup(func() { _ = bucket.AbortMultipartUpload(ctx, key, uploadID) })

			etags := make([]storage.MultipartPart, 0, len(parts))
			for i, p := range parts {
				etag, err := bucket.UploadPart(ctx, key, uploadID, i+1, int64(len(p)), strings.NewReader(p))
				if err != nil {
					t.Fatalf("UploadPart %d with mode %q: %v", i+1, mode, err)
				}
				etags = append(etags, storage.MultipartPart{Number: i + 1, ETag: etag})
			}
			if err := bucket.CompleteMultipartUpload(ctx, key, uploadID, etags); err != nil {
				t.Fatalf("CompleteMultipartUpload with mode %q: %v", mode, err)
			}

			st, err := probe.StatObject(ctx, cfg.Bucket, key, minio.StatObjectOptions{})
			if err != nil {
				t.Fatalf("StatObject: %v", err)
			}
			assertRecordedSSE(t, st.Metadata, mode)

			want := strings.Join(parts, "")
			if got := readBack(t, probe, cfg.Bucket, key); got != want {
				t.Errorf("assembled body = %q, want %q", got, want)
			}
		})
	}
}

// assertRecordedSSE checks what the store itself wrote down about the object.
//
// The expected value is the wire algorithm ("AES256"), not our mode name ("s3"):
// the point is that the far end recorded encryption, and it is free to have
// translated our spelling into the standard one. For none, the absence of the
// header is the assertion -- an unencrypted bucket is the default here, so a
// stray AES256 would mean mode=none leaked encryption settings from another test.
func assertRecordedSSE(t *testing.T, md http.Header, mode config.SSE) {
	t.Helper()
	got := md.Get("X-Amz-Server-Side-Encryption")
	switch mode {
	case config.SSENone:
		if got != "" {
			t.Errorf("mode=none but store recorded %q: encryption was applied when none was configured", got)
		}
	case config.SSES3:
		if got != "AES256" {
			t.Errorf("mode=s3 recorded SSE header %q, want %q", got, "AES256")
		}
	default:
		t.Fatalf("assertRecordedSSE: unhandled mode %q", mode)
	}
}

func readBack(t *testing.T, c *minio.Client, bucket, key string) string {
	t.Helper()
	obj, err := c.GetObject(context.Background(), bucket, key, minio.GetObjectOptions{})
	if err != nil {
		t.Fatalf("GetObject %s: %v", key, err)
	}
	defer obj.Close()
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(obj); err != nil {
		t.Fatalf("read back %s: %v", key, err)
	}
	return buf.String()
}
