//go:build integration

package integration

import (
	"errors"
	"testing"
	"time"

	"morse/server/internal/chats"
)

func unread(lastSeq, lastReadSeq int64) int64 {
	if lastSeq > lastReadSeq {
		return lastSeq - lastReadSeq
	}
	return 0
}

func TestChatListOrderingAndUnread(t *testing.T) {
	env := infra(t)
	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	ab := env.newDirect(t, a, b)
	ac := env.newDirect(t, a, c)

	env.sendN(t, ab, a.ID, 3)
	env.sendN(t, ac, a.ID, 1)

	// A's list: newest activity first (ac), then ab.
	rows, err := env.db.ListChats(ctx, a.ID)
	if err != nil {
		t.Fatalf("ListChats(A): %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("A list len = %d, want 2", len(rows))
	}
	if rows[0].ID != ac || rows[1].ID != ab {
		t.Fatalf("A ordering = %s,%s want %s,%s", rows[0].ID, rows[1].ID, ac, ab)
	}
	if unread(rows[0].LastSeq, rows[0].LastReadSeq) != 1 || unread(rows[1].LastSeq, rows[1].LastReadSeq) != 3 {
		t.Fatalf("A unread = (%d,%d), want (1,3)", unread(rows[0].LastSeq, rows[0].LastReadSeq), unread(rows[1].LastSeq, rows[1].LastReadSeq))
	}

	list, err := env.chats.List(ctx, a.ID)
	if err != nil {
		t.Fatalf("Chats.List(A): %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("Chats.List len = %d, want 2", len(list))
	}
	if list[0].UnreadCount != 1 || list[1].UnreadCount != 3 {
		t.Fatalf("DTO unread = (%d,%d), want (1,3)", list[0].UnreadCount, list[1].UnreadCount)
	}

	// B reads everything in ab: unread drops to zero, ordering by last_seq.
	if _, err := env.db.MarkRead(ctx, ab, b.ID, 3); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	brows, err := env.db.ListChats(ctx, b.ID)
	if err != nil || len(brows) != 1 || unread(brows[0].LastSeq, brows[0].LastReadSeq) != 0 {
		t.Fatalf("B list = %+v err %v, want single row unread 0", brows, err)
	}

	// Pinning ab drives it above ac regardless of recency.
	if err := env.chats.Pin(ctx, a.ID, ab, true); err != nil {
		t.Fatalf("Pin: %v", err)
	}
	rows, err = env.db.ListChats(ctx, a.ID)
	if err != nil || rows[0].ID != ab {
		t.Fatalf("post-pin ordering = %s, %v want %s first", rows[0].ID, err, ab)
	}
}

func TestPinArchiveMuteAndAccessControl(t *testing.T) {
	env := infra(t)
	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	if err := env.chats.Archive(ctx, a.ID, chatID, true); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	until := time.Now().Add(2 * time.Hour)
	if err := env.chats.Mute(ctx, b.ID, chatID, &until); err != nil {
		t.Fatalf("Mute: %v", err)
	}

	rows, err := env.db.ListChats(ctx, a.ID)
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	if len(rows) != 1 || !rows[0].IsArchived {
		t.Fatalf("archived flag not persisted: %+v", rows)
	}

	brows, err := env.db.ListChats(ctx, b.ID)
	if err != nil {
		t.Fatalf("ListChats(B): %v", err)
	}
	if len(brows) != 1 || brows[0].MutedUntil == nil {
		t.Fatalf("mute not persisted for B: %+v", brows)
	}

	// Unmute via nil immediately lifts the binder.
	if err := env.chats.Mute(ctx, b.ID, chatID, nil); err != nil {
		t.Fatalf("Mute(nil): %v", err)
	}
	brows, _ = env.db.ListChats(ctx, b.ID)
	if brows[0].MutedUntil != nil {
		t.Fatal("Mute(nil) did not clear mute")
	}

	// Non-members cannot mutate anything.
	if err := env.chats.Pin(ctx, c.ID, chatID, true); !errors.Is(err, chats.ErrNotMember) {
		t.Fatalf("C pin: err = %v, want ErrNotMember", err)
	}
	if _, err := env.chats.List(ctx, c.ID); err != nil {
		t.Fatalf("C list: %v", err)
	}
	if err := env.chats.Mute(ctx, c.ID, chatID, &until); !errors.Is(err, chats.ErrNotMember) {
		t.Fatalf("C mute: err = %v, want ErrNotMember", err)
	}
}

func TestGetOrCreateDirectIsStable(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)

	c1, created1, err := env.db.GetOrCreateDirect(ctx, a.ID, b.ID)
	if err != nil {
		t.Fatalf("GetOrCreateDirect: %v", err)
	}
	if !created1 {
		t.Fatal("first GetOrCreateDirect not created")
	}
	c2, created2, err := env.db.GetOrCreateDirect(ctx, b.ID, a.ID)
	if err != nil || created2 || c1.ID != c2.ID {
		t.Fatalf("second GetOrCreateDirect = created %v id %s vs %s, err %v", created2, c2.ID, c1.ID, err)
	}
}

func TestDeleteChatForEveryone(t *testing.T) {
	env := infra(t)
	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	ab := env.newDirect(t, a, b)
	env.sendN(t, ab, a.ID, 2)

	// A non-member cannot delete the conversation.
	if err := env.chats.Delete(ctx, c.ID, ab); err == nil {
		t.Fatal("Delete by non-member: want error, got nil")
	}

	// A member deletes it for everyone.
	if err := env.chats.Delete(ctx, a.ID, ab); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// The conversation is gone from both members' chat lists.
	for name, id := range map[string]string{"A": a.ID, "B": b.ID} {
		list, err := env.chats.List(ctx, id)
		if err != nil {
			t.Fatalf("List(%s): %v", name, err)
		}
		for _, dto := range list {
			if dto.ID == ab {
				t.Fatalf("%s still lists deleted chat %s", name, ab)
			}
		}
	}

	// Messages were removed by cascade; re-deleting is a not-found.
	if err := env.chats.Delete(ctx, b.ID, ab); err == nil {
		t.Fatal("second Delete: want error, got nil")
	}
}
