// Package secret holds the opaque-token primitives shared by every credential
// in Bloom: refresh tokens (auth) and bot tokens (bots).
//
// These live in one place on purpose. Each credential that stores "the same
// kind of thing" is a temptation to copy the block, and the parameters below are
// security parameters, not preferences: a copy that drifts means a credential
// verified with weaker parameters than the one it was issued under, with no
// compiler signal and no test failing. There is now one definition of how a
// Bloom token is generated, indexed, hashed and checked.
//
// The two-column scheme this implements is the one auth_sessions has always
// used, and the reasoning is worth keeping in one place too:
//
//   - A bare sha256 digest of a high-entropy token is fine as an *indexed
//     lookup key* — it is deterministic, so it finds the row, and there is no
//     comparison to time.
//   - It is wrong as a *credential*, because sha256 is fast enough to brute
//     force anything weaker, and a database dump then becomes a cracking target
//     for anything that was not 256 bits of crypto/rand.
//
// So a token is stored twice: LookupHash finds the row, Hash is what Verify
// actually checks.
package secret

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id parameters. These are the values auth has always used for refresh
// tokens, carried over unchanged: bots inherit them rather than choosing their
// own. They are read from the verifier string rather than assumed on verify (see
// Verify), so a stored token keeps verifying under the parameters it was created
// with if these are ever raised.
const (
	argonTime    uint32 = 1
	argonMemory  uint32 = 64 * 1024
	argonThreads uint8  = 4
	argonKeyLen  uint32 = 32
	argonSaltLen        = 16
)

// TokenBytes is the entropy of a token. 32 bytes = 256 bits, which is the
// width that makes "a digest of it cannot be brute-forced" true. Do not lower
// it: LookupHash is a digest, and the digest's strength is the token's.
const TokenBytes = 32

var errMalformedHash = errors.New("secret: malformed stored token hash")

// New mints a 256-bit opaque token. It is never a JWT: it is a bearer secret
// that has to be revocable server-side, and a self-contained signed token could
// not be.
func New() (string, error) {
	b := make([]byte, TokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// LookupHash is the fast, deterministic digest used to index credential rows.
func LookupHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// LookupBytes is LookupHash for callers that store a digest as bytea, matching
// how invite links store theirs.
func LookupBytes(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Hash computes a salted argon2id verifier for storage.
func Hash(token string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	h := argon2.IDKey([]byte(token), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(h)), nil
}

// Verify checks a presented token against a stored verifier.
//
// The memory, iteration and thread counts are parsed out of the stored string
// rather than taken from the constants above, so a verifier written under older
// parameters keeps verifying after they are raised. A malformed string is a
// failed verification and not an error: it is a row that cannot be used, and
// returning an error there would turn one bad row into a 500 on the login path.
func Verify(token, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 6 {
		return false
	}
	var memory uint32
	var iters uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iters, &threads); err != nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(token), salt, iters, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}
