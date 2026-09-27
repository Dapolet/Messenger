package chats

import (
	"testing"

	"bloom/server/internal/store"
)

func TestPrivacy(t *testing.T) {
	cases := []struct {
		name    string
		privacy []byte
		want    string
	}{
		{"nil privacy", nil, "everyone"},
		{"empty privacy", []byte{}, "everyone"},
		{"nobody", []byte(`{"last_seen":"nobody"}`), "nobody"},
		{"contacts", []byte(`{"last_seen":"contacts","profile_photo":"everyone"}`), "contacts"},
		{"missing key", []byte(`{"profile_photo":"everyone"}`), "everyone"},
		{"malformed json", []byte(`{not json`), "everyone"},
		{"non-string value", []byte(`{"last_seen":5}`), "everyone"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Privacy(&store.User{Privacy: c.privacy}); got != c.want {
				t.Fatalf("Privacy() = %q, want %q", got, c.want)
			}
		})
	}
}
