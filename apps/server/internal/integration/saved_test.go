//go:build integration

package integration

import (
	"sync"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

// TestSavedMessagesGetOrCreate covers the Saved Messages lifecycle: the first
// call creates the conversation, later calls are no-ops returning the same id,
// and concurrent calls (several devices syncing at once) converge on one chat.
func TestSavedMessagesGetOrCreate(t *testing.T) {
	env := infra(t)
	a := env.newUser(t)

	first, created, err := env.db.GetOrCreateSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetOrCreateSaved: %v", err)
	}
	if !created {
		t.Fatal("first GetOrCreateSaved: created = false, want true")
	}
	if first.Kind != "saved" {
		t.Fatalf("kind = %q, want \"saved\"", first.Kind)
	}
	if first.Title == nil || *first.Title != store.SavedTitle {
		t.Fatalf("title = %v, want %q", first.Title, store.SavedTitle)
	}
	if first.OwnerID != a.ID {
		t.Fatalf("owner = %q, want %q", first.OwnerID, a.ID)
	}

	// Idempotent: same conversation, no second creation.
	second, created, err := env.db.GetOrCreateSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetOrCreateSaved (repeat): %v", err)
	}
	if created {
		t.Fatal("repeat GetOrCreateSaved: created = true, want false")
	}
	if second.ID != first.ID {
		t.Fatalf("repeat GetOrCreateSaved id = %s, want %s", second.ID, first.ID)
	}

	// The orphan conversation from the throwaway first call was cleaned up:
	// saved_chats is keyed by user, so only one row may exist.
	var n int
	if err := env.db.Pool.QueryRow(ctx,
		`select count(*) from saved_chats where user_id = $1::uuid`, a.ID).Scan(&n); err != nil {
		t.Fatalf("count saved_chats: %v", err)
	}
	if n != 1 {
		t.Fatalf("saved_chats rows = %d, want 1", n)
	}
}

// TestSavedMessagesConcurrentGetOrCreate is the race the user_id primary key
// exists for: every racing caller must get the same conversation, and the
// losers' speculative conversations must be deleted rather than orphaned.
func TestSavedMessagesConcurrentGetOrCreate(t *testing.T) {
	env := infra(t)
	a := env.newUser(t)

	const racers = 8
	ids := make([]string, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			c, _, err := env.db.GetOrCreateSaved(ctx, a.ID)
			if err != nil {
				t.Errorf("racer %d: %v", i, err)
				return
			}
			ids[i] = c.ID
		}(i)
	}
	close(start)
	wg.Wait()

	for i, id := range ids {
		if id == "" {
			t.Fatalf("racer %d returned no conversation", i)
		}
		if id != ids[0] {
			t.Fatalf("racer %d got %s, want %s (all callers must converge)", i, id, ids[0])
		}
	}

	// Exactly one conversation must survive: the winner. Losers delete theirs
	// inside the same transaction that discovers the conflict.
	var convs int
	if err := env.db.Pool.QueryRow(ctx,
		`select count(*) from conversations c
		 join saved_chats sc on sc.conversation_id = c.id
		 where sc.user_id = $1::uuid and c.kind = 'saved'`, a.ID).Scan(&convs); err != nil {
		t.Fatalf("count saved conversations: %v", err)
	}
	if convs != 1 {
		t.Fatalf("saved conversations = %d, want 1", convs)
	}
}

// TestSavedMessagesSortsToTop pins the list ordering: Saved Messages outranks
// user-pinned chats and recency, and appears pinned with no peer.
func TestSavedMessagesSortsToTop(t *testing.T) {
	env := infra(t)
	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)

	// A has an ordinary chat and a pinned one, both recently active.
	ab := env.newDirect(t, a, b)
	ac := env.newDirect(t, a, c)
	env.sendN(t, ab, b.ID, 5)
	env.sendN(t, ac, c.ID, 1)
	if err := env.db.PinChat(ctx, a.ID, ab, true); err != nil {
		t.Fatalf("PinChat: %v", err)
	}

	savedChat, _, err := env.db.GetOrCreateSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetOrCreateSaved: %v", err)
	}
	// Activity in another chat must not dislodge it from the top.
	env.sendN(t, ac, c.ID, 3)

	rows, err := env.db.ListChats(ctx, a.ID)
	if err != nil {
		t.Fatalf("ListChats: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("A list len = %d, want 3", len(rows))
	}
	if rows[0].ID != savedChat.ID {
		t.Fatalf("first row = %s (%s), want saved chat %s", rows[0].ID, rows[0].Kind, savedChat.ID)
	}
	if rows[0].Kind != "saved" {
		t.Fatalf("first row kind = %q, want \"saved\"", rows[0].Kind)
	}
	if !rows[0].IsPinned {
		t.Fatal("saved chat must be pinned")
	}
	// Peerless: a self-chat has no other member, so no peer may be resolved.
	if rows[0].PeerID != nil {
		t.Fatalf("saved chat peer = %s, want none", *rows[0].PeerID)
	}

	// Pinning an ordinary chat does not outrank the saved one.
	if rows[1].ID != ab {
		t.Fatalf("second row = %s, want pinned chat %s", rows[1].ID, ab)
	}
}

// TestStartSavedDTO checks the service DTO the REST handler returns: peerless,
// titled, pinned, and idempotent across repeat calls.
func TestStartSavedDTO(t *testing.T) {
	env := infra(t)
	a := env.newUser(t)

	dto, err := env.chats.StartSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("StartSaved: %v", err)
	}
	if dto.Kind != "saved" {
		t.Fatalf("dto kind = %q, want \"saved\"", dto.Kind)
	}
	if dto.Title == nil || *dto.Title != store.SavedTitle {
		t.Fatalf("dto title = %v, want %q", dto.Title, store.SavedTitle)
	}
	if dto.Peer != nil {
		t.Fatalf("dto peer = %s, want nil", dto.Peer)
	}
	if !dto.IsPinned {
		t.Fatal("dto must be pinned")
	}
	if dto.LastSeq != 0 || dto.UnreadCount != 0 {
		t.Fatalf("dto seq/unread = %d/%d, want 0/0", dto.LastSeq, dto.UnreadCount)
	}

	again, err := env.chats.StartSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("StartSaved (repeat): %v", err)
	}
	if again.ID != dto.ID {
		t.Fatalf("repeat StartSaved id = %s, want %s", again.ID, dto.ID)
	}
}

// TestSavedMessagesAcceptsMessages proves the saved chat is a normal
// conversation: the owner can write to it and read the thread back. This is
// what makes forwarding into it work.
func TestSavedMessagesAcceptsMessages(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)

	dto, err := env.chats.StartSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("StartSaved: %v", err)
	}
	env.sendN(t, dto.ID, a.ID, 3)

	// A forward from a real chat into Saved Messages lands there.
	src := env.newDirect(t, a, b)
	original, _, err := env.messages.Send(ctx, b.ID, textReq(src, uuid.NewString(), "keep me"))
	if err != nil {
		t.Fatalf("Send source: %v", err)
	}
	forwarded, created, err := env.messages.Forward(ctx, a.ID, &rpc.ForwardMessage{
		ConversationId:       dto.ID,
		ClientMessageId:      uuid.NewString(),
		SourceConversationId: src,
		SourceMessageId:      original.Id,
	})
	if err != nil {
		t.Fatalf("Forward into saved: %v", err)
	}
	if !created {
		t.Fatal("forward created = false, want true")
	}
	if forwarded.GetConversationId() != dto.ID {
		t.Fatalf("forward landed in %s, want %s", forwarded.GetConversationId(), dto.ID)
	}
	if forwarded.GetContent().GetText().GetText() != "keep me" {
		t.Fatalf("forward text = %q, want source text", forwarded.GetContent().GetText().GetText())
	}

	msgs, _, err := env.messages.List(ctx, dto.ID, 1<<30, 50, a.ID)
	if err != nil {
		t.Fatalf("List saved: %v", err)
	}
	if len(msgs) != 4 {
		t.Fatalf("saved thread len = %d, want 4", len(msgs))
	}
}

// TestSavedMessagesIsPerUser guards the isolation boundary: a second user gets
// their own chat and can never see the first one's.
func TestSavedMessagesIsPerUser(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)

	aSaved, err := env.chats.StartSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("StartSaved(A): %v", err)
	}
	bSaved, err := env.chats.StartSaved(ctx, b.ID)
	if err != nil {
		t.Fatalf("StartSaved(B): %v", err)
	}
	if aSaved.ID == bSaved.ID {
		t.Fatal("two users must not share one saved chat")
	}

	// B is not a member of A's saved chat.
	ok, err := env.db.IsMember(ctx, b.ID, aSaved.ID)
	if err != nil {
		t.Fatalf("IsMember: %v", err)
	}
	if ok {
		t.Fatal("B must not be a member of A's saved chat")
	}

	// Nor does it leak into B's chat list.
	bRows, err := env.db.ListChats(ctx, b.ID)
	if err != nil {
		t.Fatalf("ListChats(B): %v", err)
	}
	for _, r := range bRows {
		if r.ID == aSaved.ID {
			t.Fatal("A's saved chat appeared in B's list")
		}
	}
	if len(bRows) != 1 || bRows[0].ID != bSaved.ID {
		t.Fatalf("B list = %+v, want only B's own saved chat %s", bRows, bSaved.ID)
	}
}
