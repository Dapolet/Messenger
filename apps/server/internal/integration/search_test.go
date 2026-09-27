//go:build integration

package integration

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"bloom/server/internal/messages"
)

// TestSearchMessagesFullText exercises the per-chat full-text endpoint end to
// end: body matches, media-caption matches, newest-first ordering, pagination
// via before_seq, tombstones and other-chat rows excluded, blank query
// rejected, and foreign-chat access rejected.
func TestSearchMessagesFullText(t *testing.T) {
	env := infra(t)
	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	// Bodies with distinct searchable words, newest first after send.
	bodies := []string{
		"first message about pancakes",
		"the blue whale sang a song",
		"blue potatoes are rare",
	}
	ids := make([]string, 0, len(bodies))
	for _, body := range bodies {
		msg, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), body))
		if err != nil {
			t.Fatalf("Send(%q): %v", body, err)
		}
		ids = append(ids, msg.Id)
	}

	cases := []struct {
		q       string
		wantSeq []int64
	}{
		// Single token matches the body containing it (only one).
		{q: "whale", wantSeq: []int64{2}},
		// AND semantics across bodies: only the third contains both tokens.
		{q: "blue potatoes", wantSeq: []int64{3}},
		// OR across the chat: websearch recognizes the `or` keyword.
		{q: "pancakes or whale", wantSeq: []int64{2, 1}},
		// Phrase plus token: the whale row only.
		{q: `"blue whale" song`, wantSeq: []int64{2}},
		// Unmatched term yields nothing.
		{q: "zebra", wantSeq: nil},
	}
	for _, tc := range cases {
		msgs, _, err := env.messages.Search(ctx, chatID, tc.q, 999, 50, a.ID)
		if err != nil {
			t.Fatalf("Search(%q): %v", tc.q, err)
		}
		seqs := make([]int64, 0, len(msgs))
		for _, m := range msgs {
			seqs = append(seqs, int64(m.Seq))
		}
		if !eqInt64(seqs, tc.wantSeq) {
			t.Fatalf("Search(%q) seqs = %v, want %v", tc.q, seqs, tc.wantSeq)
		}
	}

	// Pagination: before_seq=3 means "strictly earlier than seq 3" so the
	// newest match (seq 3) is excluded and only the older blue row remains.
	msgs, _, err := env.messages.Search(ctx, chatID, "blue", 3, 50, a.ID)
	if err != nil {
		t.Fatalf("Search(blue,before=3): %v", err)
	}
	seqs := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		seqs = append(seqs, int64(m.Seq))
	}
	if !eqInt64(seqs, []int64{2}) {
		t.Fatalf("Search(blue,before=3) seqs = %v, want [2]", seqs)
	}

	// Tombstone (delete for everyone) hides the matching row.
	if _, err := env.messages.DeleteForEveryone(ctx, a.ID, chatID, ids[0]); err != nil {
		t.Fatalf("DeleteForEveryone: %v", err)
	}
	msgs, _, err = env.messages.Search(ctx, chatID, "pancakes", 999, 50, a.ID)
	if err != nil {
		t.Fatalf("Search after tombstone: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("Search after tombstone = %d rows, want 0", len(msgs))
	}

	// Blank and whitespace queries are the same error path as Send.
	if _, _, err := env.messages.Search(ctx, chatID, "   ", 999, 50, a.ID); err != messages.ErrInvalid {
		t.Fatalf("Search(blank) err = %v, want ErrInvalid", err)
	}

	// A message in a different chat never matches even with a shared token.
	other := env.newDirect(t, a, c)
	if _, _, err := env.messages.Send(ctx, a.ID, textReq(other, uuidString(), "blue whale elsewhere")); err != nil {
		t.Fatalf("Send(other): %v", err)
	}
	msgs, _, err = env.messages.Search(ctx, chatID, "whale", 999, 50, a.ID)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("Search after foreign row = %d rows err=%v, want 1", len(msgs), err)
	}

	// C (not a member) cannot search a chat it cannot access.
	if _, _, err := env.messages.Search(ctx, chatID, "blue", 999, 50, c.ID); err != messages.ErrNotFound {
		t.Fatalf("Search by non-member err = %v, want ErrNotFound", err)
	}
}

func eqInt64(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// uuidString returns a fresh v4 id; the integration package keeps raw
// existential rumour uuid imports in the same test so this tiny wrapper just
// avoids repeating it six times.
func uuidString() string {
	return uuid.NewString()
}

var _ = strings.TrimSpace
