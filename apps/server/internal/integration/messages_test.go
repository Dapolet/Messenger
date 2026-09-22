//go:build integration

package integration

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/messages"
	"morse/server/internal/rpc"
)

// sendN delivers n messages from a to b in chat, returning their seqs.
func (e *testEnv) sendN(t *testing.T, chatID, from string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, _, err := e.messages.Send(ctx, from, textReq(chatID, uuid.NewString(), "m")); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
}

func TestListMessagesBeforeAndDifference(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	env.sendN(t, chatID, a.ID, 30)

	rows, err := env.db.ListMessagesBefore(ctx, chatID, 999, 100)
	if err != nil {
		t.Fatalf("ListMessagesBefore: %v", err)
	}
	if len(rows) != 30 {
		t.Fatalf("ListMessagesBefore len = %d, want 30", len(rows))
	}
	for i := 1; i < len(rows); i++ {
		if rows[i].Seq >= rows[i-1].Seq {
			t.Fatalf("ListMessagesBefore not newest-first: %d >= %d", rows[i].Seq, rows[i-1].Seq)
		}
	}

	// beforeSeq is exclusive and clamps to sane ranges.
	rows, err = env.db.ListMessagesBefore(ctx, chatID, 5, 100)
	if err != nil {
		t.Fatalf("ListMessagesBefore(before=5): %v", err)
	}
	if len(rows) != 4 || rows[0].Seq != 4 {
		t.Fatalf("ListMessagesBefore(before=5) = %+v, want 4 rows ending at seq 4", rows)
	}

	// Limit clamps when out of bounds (30 rows, defaults to 50 max).
	rows, err = env.db.ListMessagesBefore(ctx, chatID, 999, 0)
	if err != nil || len(rows) != 30 {
		t.Fatalf("ListMessagesBefore(limit=0) len = %d err = %v, want all 30", len(rows), err)
	}

	// Difference resumes strictly after a cursor, ascending.
	diff, watermark, err := env.messages.Difference(ctx, chatID, 27, 100, a.ID)
	if err != nil {
		t.Fatalf("Difference: %v", err)
	}
	if watermark != 30 {
		t.Fatalf("Difference watermark = %d, want 30", watermark)
	}
	if len(diff) != 3 {
		t.Fatalf("Difference len = %d, want 3", len(diff))
	}
	if diff[0].Seq != 28 || diff[1].Seq != 29 || diff[2].Seq != 30 {
		t.Fatalf("Difference order = %d,%d,%d want 28,29,30", diff[0].Seq, diff[1].Seq, diff[2].Seq)
	}
}

func TestMarkReadAndDeliveredBounded(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	env.sendN(t, chatID, a.ID, 5)

	if got, err := env.db.MarkDelivered(ctx, chatID, b.ID, 3); err != nil || got != 3 {
		t.Fatalf("MarkDelivered(3) = %d, %v", got, err)
	}
	if got, err := env.db.MarkRead(ctx, chatID, b.ID, 3); err != nil || got != 3 {
		t.Fatalf("MarkRead(3) = %d, %v", got, err)
	}
	delivered, read, err := env.db.ReadState(ctx, chatID, b.ID)
	if err != nil || delivered != 3 || read != 3 {
		t.Fatalf("ReadState = (%d,%d), %v want (3,3)", delivered, read, err)
	}

	// Read past the watermark clamps to it.
	if got, err := env.db.MarkRead(ctx, chatID, b.ID, 999); err != nil || got != 5 {
		t.Fatalf("MarkRead(999) = %d, %v want clamped 5", got, err)
	}
	delivered, read, _ = env.db.ReadState(ctx, chatID, b.ID)
	if delivered != 3 || read != 5 {
		t.Fatalf("ReadState after clamp = (%d,%d), want (3,5)", delivered, read)
	}

	// Backwards moves are rejected without lowering the watermark.
	if got, err := env.db.MarkRead(ctx, chatID, b.ID, 2); err != nil || got != 2 {
		t.Fatalf("MarkRead(2) = %d, %v", got, err)
	}
	_, read, _ = env.db.ReadState(ctx, chatID, b.ID)
	if read != 5 {
		t.Fatalf("MarkRead(2) lowered read watermark to %d, want 5", read)
	}
}

func TestEditDeleteOwnership(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "original"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	edit := func(text string) *rpc.MessageContent {
		return &rpc.MessageContent{
			Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: text}},
		}
	}

	// Owner edits fine.
	edited, err := env.messages.Edit(ctx, a.ID, chatID, msg.Id, edit("revised"))
	if err != nil {
		t.Fatalf("Edit: %v", err)
	}
	if edited.EditedAt == nil || *edited.EditedAt == 0 {
		t.Fatal("edited message missing edited_at stamp")
	}

	// Non-owner cannot edit or delete.
	if _, err := env.messages.Edit(ctx, b.ID, chatID, msg.Id, edit("hijack")); !errors.Is(err, messages.ErrNotOwned) {
		t.Fatalf("B edit by non-owner: err = %v, want ErrNotOwned", err)
	}
	if _, err := env.messages.DeleteForEveryone(ctx, b.ID, chatID, msg.Id); !errors.Is(err, messages.ErrNotOwned) {
		t.Fatalf("Delete by non-owner: err = %v, want ErrNotOwned", err)
	}

	// Unknown message id surfaces ErrNotFound.
	if _, err := env.messages.Edit(ctx, a.ID, chatID, uuid.NewString(), edit("x")); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Edit unknown id: err = %v, want ErrNotFound", err)
	}

	// Owner delete tombstones and is idempotent-friendly on re-delete lookup.
	deleted, err := env.messages.DeleteForEveryone(ctx, a.ID, chatID, msg.Id)
	if err != nil {
		t.Fatalf("DeleteForEveryone: %v", err)
	}
	if deleted.DeletedAt == nil || *deleted.DeletedAt == 0 {
		t.Fatal("deleted message missing deleted_at stamp")
	}
}
