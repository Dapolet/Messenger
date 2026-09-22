package users

import (
	"strings"
	"testing"
)

func TestValidUsername(t *testing.T) {
	valid := []string{"alice", "a_b.c", "user_123", "abc"}
	for _, u := range valid {
		if !validUsername(u) {
			t.Errorf("validUsername(%q) = false, want true", u)
		}
	}

	invalid := []string{"", "ab", "x", "Alice", "user name", "u@ser", "with-dash", strings.Repeat("a", 33)}
	for _, u := range invalid {
		if validUsername(u) {
			t.Errorf("validUsername(%q) = true, want false", u)
		}
	}
}

func TestValidPrivacyChoice(t *testing.T) {
	for _, v := range []string{"everyone", "contacts", "nobody"} {
		if !validPrivacyChoice(v) {
			t.Errorf("validPrivacyChoice(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"", "all", "friends", "EVERYONE"} {
		if validPrivacyChoice(v) {
			t.Errorf("validPrivacyChoice(%q) = true, want false", v)
		}
	}
}

func TestBucket(t *testing.T) {
	if bucket("Alice") != "Alice" {
		t.Fatal("bucket must be identity")
	}
}
