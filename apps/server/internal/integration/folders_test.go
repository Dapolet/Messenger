//go:build integration

package integration

import (
	"testing"

	"morse/server/internal/folders"
	"morse/server/internal/store"
)

func chatIDsEqual(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func assertChatIDs(t *testing.T, label string, got, want []string) {
	t.Helper()
	if !chatIDsEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", label, got, want)
	}
}

func assertFolderList(t *testing.T, label string, got []folders.DTO, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: len = %d, want %d", label, len(got), len(want))
	}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("%s: order[%d] = %s, want %s", label, i, got[i].ID, want[i])
		}
	}
}

// TestFoldersCRUDAndFilterSemantics drives the whole folder lifecycle end to
// end through the real services: create with an empty filter (resolves every
// non-archived chat, newest activity first), update to unread-only, exclusion
// beating inclusion, ownership isolation, tab-bar reorder, and delete.
func TestFoldersCRUDAndFilterSemantics(t *testing.T) {
	env := infra(t)
	a, b, c, d, e := env.newUser(t), env.newUser(t), env.newUser(t), env.newUser(t), env.newUser(t)

	// A has four 1:1 chats: one untouched (no messages), one read, one unread,
	// one archived-with-unread (must never appear in any folder).
	chat1 := env.newDirect(t, a, b)
	chat2 := env.newDirect(t, a, c)
	chat3 := env.newDirect(t, a, d)
	chat4 := env.newDirect(t, a, e)

	env.sendN(t, chat1, b.ID, 1) // unread for a
	env.sendN(t, chat2, c.ID, 2) // unread for a
	env.sendN(t, chat3, d.ID, 3) // unread, then marked read below
	env.sendN(t, chat4, e.ID, 4) // unread but archived below

	if _, err := env.db.MarkRead(ctx, chat3, a.ID, 3); err != nil {
		t.Fatalf("MarkRead(chat3): %v", err)
	}
	if err := env.chats.Archive(ctx, a.ID, chat4, true); err != nil {
		t.Fatalf("Archive(chat4): %v", err)
	}

	// --- create (empty filter) ------------------------------------------------
	created, err := env.folders.Create(ctx, a.ID, "Work", store.FolderFilter{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Empty filter picks every non-archived chat that has any activity
	// (chat1, chat2, chat3 — chat4 is archived), newest activity first in the
	// folder: chat3 saw the most recent message, then chat2, then chat1.
	assertChatIDs(t, "empty filter", created.ChatIDs, []string{chat3, chat2, chat1})

	// --- update: unread-only ---------------------------------------------------
	upd, err := env.folders.Update(ctx, a.ID, created.ID, "Work", store.FolderFilter{UnreadOnly: true})
	if err != nil {
		t.Fatalf("Update unread: %v", err)
	}
	// chat3 is read → drops; chat2 and chat1 stay unread.
	assertChatIDs(t, "unread", upd.ChatIDs, []string{chat2, chat1})

	// --- update: include + exclude (exclusion wins) ----------------------------
	upd, err = env.folders.Update(ctx, a.ID, created.ID, "Work", store.FolderFilter{
		IncludeChatIDs: []string{chat1, chat2, chat3},
		ExcludeChatIDs: []string{chat2},
	})
	if err != nil {
		t.Fatalf("Update include/exclude: %v", err)
	}
	// chat2 excluded despite being included; chat3 included (read is fine),
	// chat1 included. Order follows activity (chat1 < chat3? chat3 has last
	// seq 3 > chat1 seq 1, but ordering is by last_seq desc → chat3 first).
	assertChatIDs(t, "include+exclude", upd.ChatIDs, []string{chat3, chat1})

	// --- foreign-owner isolation ----------------------------------------------
	if _, err := env.folders.Get(ctx, b.ID, created.ID); err != folders.ErrNotFound {
		t.Fatalf("Get by foreign user = %v, want ErrNotFound", err)
	}
	if err := env.folders.Delete(ctx, b.ID, created.ID); err != folders.ErrNotFound {
		t.Fatalf("Delete by foreign user = %v, want ErrNotFound", err)
	}

	// --- second folder + reorder -----------------------------------------------
	f2, err := env.folders.Create(ctx, a.ID, "Family", store.FolderFilter{UnreadOnly: true})
	if err != nil {
		t.Fatalf("Create f2: %v", err)
	}
	if err := env.folders.Reorder(ctx, a.ID, []string{f2.ID, created.ID}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}
	list, err := env.folders.List(ctx, a.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	assertFolderList(t, "reordered", list, f2.ID, created.ID)

	// --- delete ----------------------------------------------------------------
	if err := env.folders.Delete(ctx, a.ID, created.ID); err != nil {
		t.Fatalf("Delete own: %v", err)
	}
	if _, err := env.folders.Get(ctx, a.ID, created.ID); err != folders.ErrNotFound {
		t.Fatalf("Get after delete = %v, want ErrNotFound", err)
	}
}
