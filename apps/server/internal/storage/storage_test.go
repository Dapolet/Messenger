package storage

import (
	"net/http"
	"strings"
	"testing"

	"github.com/minio/minio-go/v7/pkg/encrypt"

	"bloom/server/internal/config"
)

// The point of these tests is that all four write paths agree, and that SSE is
// carried by the shared helper rather than set per call site. A multipart upload
// that declares SSE on initiation and then repeats it on a part is rejected by
// S3, so "which call sites set it" is a correctness question, not a tidiness one.

// headersOf renders the encryption headers for a put options value, which is the
// only observable form of the setting at this layer.
func headersOf(t *testing.T, sse encrypt.ServerSide) http.Header {
	t.Helper()
	h := http.Header{}
	if sse != nil {
		sse.Marshal(h)
	}
	return h
}

func TestServerSideResolvesEachConfiguredMode(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.S3
		want string // expected x-amz-server-side-encryption header, "" for none
	}{
		{name: "none", cfg: config.S3{}, want: ""},
		{name: "s3", cfg: config.S3{}.WithServerSideEncryption(config.SSES3, ""), want: "AES256"},
		{name: "kms", cfg: config.S3{}.WithServerSideEncryption(config.SSEKMS, "key-1"), want: "aws:kms"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sse, err := serverSide(tc.cfg)
			if err != nil {
				t.Fatalf("serverSide(): %v", err)
			}
			got := headersOf(t, sse).Get("X-Amz-Server-Side-Encryption")
			if got != tc.want {
				t.Errorf("SSE header = %q, want %q", got, tc.want)
			}
		})
	}
}

// KMS with no key id is the half-configured case config.Load cannot reject on
// its own, because the key id is allowed to be absent in the environment. It must
// fail here, at startup, rather than on the first upload.
func TestKMSWithoutAKeyIDIsRejected(t *testing.T) {
	cfg := config.S3{}.WithServerSideEncryption(config.SSEKMS, "")
	_, err := serverSide(cfg)
	if err == nil {
		t.Fatal("serverSide(kms, no key id) succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "BLOOM_S3_SSE_KMS_KEY_ID") {
		t.Errorf("error = %q, want it to name the variable to set", err)
	}
}

func TestUnknownModeIsRejected(t *testing.T) {
	// Unreachable through config.Load, which validates the mode, but a
	// hand-constructed Bucket must not silently write unencrypted.
	cfg := config.S3{}.WithServerSideEncryption(config.SSE("aes256"), "")
	if _, err := serverSide(cfg); err == nil {
		t.Error("serverSide(unknown mode) succeeded, want an error")
	}
}

// The four write paths all derive from putOptions. This asserts the helper, which
// is what every path calls, rather than trying to observe four HTTP round-trips.
func TestPutOptionsCarriesSSEOnEveryWritePath(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.S3
	}{
		{name: "none", cfg: config.S3{}},
		{name: "s3", cfg: config.S3{}.WithServerSideEncryption(config.SSES3, "")},
		{name: "kms", cfg: config.S3{}.WithServerSideEncryption(config.SSEKMS, "key-1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sse, err := serverSide(tc.cfg)
			if err != nil {
				t.Fatalf("serverSide(): %v", err)
			}
			b := &Bucket{sse: sse}

			// Put and CreateMultipartUpload both set the content type; Complete
			// passes an empty one because the type was declared at initiation.
			opts := b.putOptions("image/png")
			if opts.ContentType != "image/png" {
				t.Errorf("ContentType = %q, want image/png", opts.ContentType)
			}
			if opts.ServerSideEncryption == nil != (sse == nil) {
				t.Errorf("ServerSideEncryption = %v, want it to match the configured mode", opts.ServerSideEncryption)
			}

			// The initiation and completion paths must agree, or S3 refuses the
			// completion for a header mismatch.
			initOpts := b.putOptions("image/png")
			doneOpts := b.putOptions("")
			if (initOpts.ServerSideEncryption == nil) != (doneOpts.ServerSideEncryption == nil) {
				t.Error("initiation and completion disagree about SSE")
			}
		})
	}
}
