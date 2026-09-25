package auth

import (
	"strings"
	"testing"

	"morse/server/internal/config"
)

func TestNormalizeDestination(t *testing.T) {
	cases := []struct {
		kind, value, want string
	}{
		{"email", " Alice@Example.COM ", "alice@example.com"},
		{"email", "bob@mail.io", "bob@mail.io"},
		{"phone", "  +1 (555) 010-9999  ", "+1 (555) 010-9999"},
	}
	for _, c := range cases {
		if got := NormalizeDestination(c.kind, c.value); got != c.want {
			t.Errorf("NormalizeDestination(%q, %q) = %q, want %q", c.kind, c.value, got, c.want)
		}
	}
}

func TestIsValidDestination(t *testing.T) {
	valid := []struct{ kind, value string }{
		{"email", "a@b.co"},
		{"email", "first.last+tag@example.com"},
		{"phone", "+15550100100"},
		{"phone", "(555) 010-9999"},
		{"phone", "15550100100"},
	}
	for _, c := range valid {
		if !IsValidDestination(c.kind, c.value) {
			t.Errorf("IsValidDestination(%q, %q) = false, want true", c.kind, c.value)
		}
	}

	invalid := []struct{ kind, value string }{
		{"email", ""},
		{"email", "nope"},
		{"email", "@b.co"},
		{"email", "a@"},
		{"email", "space in@b.co"},
		{"email", strings.Repeat("a", 300) + "@b.co"},
		{"phone", ""},
		{"phone", "123"},
		{"phone", "abc"},
		{"phone", "+1 (555) 010-99x"},
		{"bogus", "whatever"},
	}
	for _, c := range invalid {
		if IsValidDestination(c.kind, c.value) {
			t.Errorf("IsValidDestination(%q, %q) = true, want false", c.kind, c.value)
		}
	}
}

func TestGenerateCode(t *testing.T) {
	for i := 0; i < 200; i++ {
		code, err := generateCode()
		if err != nil {
			t.Fatalf("generateCode: %v", err)
		}
		if len(code) != 6 {
			t.Fatalf("generateCode() = %q, want 6 digits", code)
		}
		for _, r := range code {
			if r < '0' || r > '9' {
				t.Fatalf("generateCode() = %q, non-digit", code)
			}
		}
	}
}

func TestIsValidCode(t *testing.T) {
	valid := []string{"000000", "123456", "999999"}
	for _, code := range valid {
		if !IsValidCode(code) {
			t.Errorf("IsValidCode(%q) = false, want true", code)
		}
	}

	invalid := []string{"", "12345", "1234567", "12345a", "12 456", "１２３４５６"}
	for _, code := range invalid {
		if IsValidCode(code) {
			t.Errorf("IsValidCode(%q) = true, want false", code)
		}
	}
}

func TestCodeHMAC(t *testing.T) {
	s := &AuthService{cfg: &config.Config{OTPHMACSecret: []byte("unit-secret-0123456789abcdef")}}
	h1 := s.codeHMAC("123456")
	h2 := s.codeHMAC("123456")
	h3 := s.codeHMAC("654321")
	if h1 != h2 {
		t.Fatalf("codeHMAC not deterministic: %s != %s", h1, h2)
	}
	if h1 == h3 {
		t.Fatalf("codeHMAC collided across codes")
	}
	if len(h1) != 64 {
		t.Fatalf("codeHMAC length = %d, want 64 (SHA-256 hex)", len(h1))
	}

	other := &AuthService{cfg: &config.Config{OTPHMACSecret: []byte("different-secret-01234567890")}}
	if h1 == other.codeHMAC("123456") {
		t.Fatalf("codeHMAC identical across secrets")
	}
}
