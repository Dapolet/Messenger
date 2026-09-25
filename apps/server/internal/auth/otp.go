package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

var (
	ErrInvalidDestination = errors.New("auth: invalid email or phone")
	ErrInvalidCode        = errors.New("auth: invalid code")
	ErrCodeExpired        = errors.New("auth: code expired")
	ErrTooManyAttempts    = errors.New("auth: too many attempts")
	ErrTooManyCodes       = errors.New("auth: too many codes requested")
	ErrInvalidToken       = errors.New("auth: invalid or expired session token")
	ErrSessionRevoked     = errors.New("auth: session revoked")
)

const otpTTL = 10 * time.Minute

// generateCode returns a 6-digit code from a CSPRNG source.
func generateCode() (string, error) {
	var digits [6]byte
	if _, err := rand.Read(digits[:]); err != nil {
		return "", err
	}
	for i := range digits {
		digits[i] = byte('0' + (digits[i] % 10))
	}
	return string(digits[:]), nil
}

func IsValidCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// codeHMAC fingerprints a code so only the digest is persisted.
func (s *AuthService) codeHMAC(code string) string {
	mac := hmac.New(sha256.New, []byte(s.cfg.OTPHMACSecret))
	mac.Write([]byte(code))
	return hex.EncodeToString(mac.Sum(nil))
}

// NormalizeDestination canonicalizes emails/phones before they touch the DB.
func NormalizeDestination(kind, value string) string {
	out := strings.TrimSpace(value)
	if kind == "email" {
		out = strings.ToLower(out)
	}
	return out
}

func IsValidDestination(kind, value string) bool {
	if value == "" || len(value) > 254 {
		return false
	}
	switch kind {
	case "email":
		// Practical validation: exactly one @, non-empty sides, no spaces.
		at := strings.IndexByte(value, '@')
		if at <= 0 || at == len(value)-1 || at > 64 {
			return false
		}
		for _, r := range value {
			if r == ' ' || r == '<' || r == '>' || r == '"' {
				return false
			}
		}
		return true
	case "phone":
		n := 0
		for _, r := range value {
			switch {
			case r >= '0' && r <= '9':
				n++
			case r == '+' || r == '-' || r == '(' || r == ')' || r == ' ':
			default:
				return false
			}
		}
		return n >= 4 && n <= 15
	default:
		return false
	}
}
