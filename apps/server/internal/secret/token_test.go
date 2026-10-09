package secret

import (
	"encoding/base64"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

// deriveWithLegacyParams computes a verifier's hash with parameters chosen by
// the caller, so the test can build a stored string that does not match this
// package's constants.
func deriveWithLegacyParams(token string, salt []byte, memory, iters uint32, threads uint8) []byte {
	return argon2.IDKey([]byte(token), salt, iters, memory, threads, 32)
}

func TestNewIsFullWidthAndUnique(t *testing.T) {
	// The width is the property everything else rests on. A digest of a
	// 128-bit token is a digest of something that can be enumerated, so
	// TokenBytes is not a tuning knob.
	if TokenBytes != 32 {
		t.Fatalf("TokenBytes = %d, want 32; LookupHash is a digest and the digest is only as strong as its input", TokenBytes)
	}
	seen := make(map[string]bool, 256)
	for i := 0; i < 256; i++ {
		tok, err := New()
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		// RawURL keeps the token path- and header-safe, so a bot token never
		// needs percent-encoding in the Authorization header.
		if _, err := base64.RawURLEncoding.DecodeString(tok); err != nil {
			t.Fatalf("token %q is not raw-url base64: %v", tok, err)
		}
		if seen[tok] {
			t.Fatalf("New returned a duplicate token after %d draws", i)
		}
		seen[tok] = true
	}
}

func TestLookupHashIsTheDigestItClaims(t *testing.T) {
	// The stored column and the index have to agree, or every lookup misses and
	// every credential looks invalid — which is the same as an outage and looks
	// like one.
	tok := "the-token"
	// A known vector rather than a recomputation: asserting the implementation
	// against itself would pass even if both were wrong, and this digest is
	// what lands in the token_lookup column.
	const sum = "c2a73fcf61dfbdcadc79a10ba330b2ef5eb66fc0a6735ed69b796bb3c97b97ae"
	if got := LookupHash(tok); got != sum {
		t.Errorf("LookupHash = %q, want %q", got, sum)
	}
	if LookupHash("a") == LookupHash("b") {
		t.Error("distinct tokens produced the same lookup hash")
	}
	if LookupHash(tok) != LookupHash(tok) {
		t.Error("LookupHash is not deterministic; it indexes a column")
	}
	if len(LookupBytes(tok)) != 32 {
		t.Errorf("LookupBytes returned %d bytes, want 32", len(LookupBytes(tok)))
	}
}

func TestHashVerifyRoundTrip(t *testing.T) {
	tok, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	stored, err := Hash(tok)
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if !strings.HasPrefix(stored, "$argon2id$") {
		t.Errorf("verifier %q is not tagged argon2id", stored)
	}
	if strings.Contains(stored, tok) {
		t.Error("the verifier embeds the token; it must be a one-way hash")
	}
	if !Verify(tok, stored) {
		t.Error("Verify rejected the token that produced the verifier")
	}
	// The near-miss matters: a verifier that accepts anything one character off
	// is not a verifier.
	if Verify(tok+"x", stored) {
		t.Error("Verify accepted a token differing by one character")
	}
	other, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if Verify(other, stored) {
		t.Error("Verify accepted an unrelated token")
	}
	// Two hashes of the same token must differ (salted), or the salt is doing
	// nothing and a precomputed table is possible.
	stored2, err := Hash(tok)
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if stored2 == stored {
		t.Error("two verifiers for the same token are identical; the salt is not random")
	}
	if !Verify(tok, stored2) {
		t.Error("Verify rejected a second valid verifier for the same token")
	}
}

// TestVerifyReadsParametersFromTheStoredString is the property that makes it safe
// to raise the parameters later. If Verify used the package constants instead of
// the ones in the stored verifier, every credential issued under the old
// parameters would stop verifying the day they changed — a self-inflicted
// mass logout, and one that only shows up in production.
func TestVerifyReadsParametersFromTheStoredString(t *testing.T) {
	tok := "legacy-token"
	// A verifier written with deliberately different parameters: t=5, m=8MiB.
	salt := []byte("0123456789abcdef")
	hash := "$argon2id$v=19$m=8192,t=5,p=1$" +
		base64.RawStdEncoding.EncodeToString(salt) + "$" +
		base64.RawStdEncoding.EncodeToString(
			deriveWithLegacyParams(tok, salt, 8192, 5, 1))

	if !Verify(tok, hash) {
		t.Error("Verify ignored the parameters in the stored verifier")
	}
	if Verify("wrong", hash) {
		t.Error("Verify accepted a wrong token under legacy parameters")
	}
}

// TestVerifyTreatsMalformedAsFailure covers the login path. A row whose verifier
// cannot be parsed is a credential that cannot be used; returning an error would
// turn one bad row into a 500 for the caller instead of a clean 401.
func TestVerifyTreatsMalformedAsFailure(t *testing.T) {
	for name, stored := range map[string]string{
		"empty":           "",
		"not argon":       "plaintext",
		"too few parts":   "$argon2id$v=19$m=1$abc",
		"bad params":      "$argon2id$v=19$m=notanumber,t=x,p=y$aaaa$bbbb",
		"bad salt b64":    "$argon2id$v=19$m=8192,t=5,p=1$!!!notb64!!!$bbbb",
		"bad hash b64":    "$argon2id$v=19$m=8192,t=5,p=1$YWJjZGVm$!!!notb64!!!",
		"hash without $":  "$argon2id$v=19$m=8192,t=5,p=1$YWJjZGVm",
		"trailing junk":   "junk$argon2id$v=19$m=8192,t=5,p=1$YWJjZGVm$YWJjZGVm",
		"wrong algorithm": "$argon2i$v=19$m=8192,t=5,p=1$YWJjZGVm$YWJjZGVm",
	} {
		if Verify("anything", stored) {
			t.Errorf("%s: Verify accepted a malformed verifier %q", name, stored)
		}
	}
}
