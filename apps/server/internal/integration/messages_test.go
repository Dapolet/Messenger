//go:build integration

package integration

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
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

	// A direct-chat peer is a member, but an unprivileged one: they hold no
	// CanDeleteOthers, so editing or deleting the other side's message is
	// refused as a permission failure rather than an ownership one.
	if _, err := env.messages.Edit(ctx, b.ID, chatID, msg.Id, edit("hijack")); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("B edit by non-owner: err = %v, want ErrForbidden", err)
	}
	if _, err := env.messages.DeleteForEveryone(ctx, b.ID, chatID, msg.Id); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("Delete by non-owner: err = %v, want ErrForbidden", err)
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

// PeerReadState backs the per-message receipt ticks. Without it the client
// cannot tell on open which of its own messages the peer has already read, so
// the whole history renders as "sent" until a new receipt happens to arrive.
func TestPeerReadState(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	env.sendN(t, chatID, a.ID, 10)

	// Fresh chat: the peer has read nothing.
	delivered, read, err := env.db.PeerReadState(ctx, chatID, a.ID)
	if err != nil {
		t.Fatalf("PeerReadState (fresh): %v", err)
	}
	if delivered != 0 || read != 0 {
		t.Fatalf("PeerReadState (fresh) = (%d, %d), want (0, 0)", delivered, read)
	}

	// Asymmetric watermarks must stay distinct, otherwise "delivered" collapses
	// into "read" and the two-tick UI is a lie.
	if _, err := env.db.MarkDelivered(ctx, chatID, b.ID, 4); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	if _, err := env.db.MarkRead(ctx, chatID, b.ID, 2); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}

	delivered, read, err = env.db.PeerReadState(ctx, chatID, a.ID)
	if err != nil {
		t.Fatalf("PeerReadState: %v", err)
	}
	if delivered != 4 || read != 2 {
		t.Fatalf("PeerReadState = (%d, %d), want (4, 2)", delivered, read)
	}

	// The observer's own watermarks are excluded, so a has read everything
	// without that leaking into what b has read.
	if _, err := env.db.MarkRead(ctx, chatID, a.ID, 10); err != nil {
		t.Fatalf("MarkRead(a): %v", err)
	}
	if _, err := env.db.MarkDelivered(ctx, chatID, a.ID, 10); err != nil {
		t.Fatalf("MarkDelivered(a): %v", err)
	}
	delivered, read, err = env.db.PeerReadState(ctx, chatID, a.ID)
	if err != nil {
		t.Fatalf("PeerReadState (after a reads): %v", err)
	}
	if delivered != 4 || read != 2 {
		t.Fatalf("PeerReadState excluded self: got (%d, %d), want (4, 2)", delivered, read)
	}

	// It is symmetric from the other side: each side sees the other's state.
	delivered, read, err = env.db.PeerReadState(ctx, chatID, b.ID)
	if err != nil {
		t.Fatalf("PeerReadState (as b): %v", err)
	}
	if delivered != 10 || read != 10 {
		t.Fatalf("PeerReadState (as b) = (%d, %d), want (10, 10)", delivered, read)
	}
}

func TestPeerReadStateGroupTakesTheFurthestMember(t *testing.T) {
	env := infra(t)
	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Team", a.ID, b.ID, c.ID)
	env.sendN(t, chatID, a.ID, 10)

	if _, err := env.db.MarkRead(ctx, chatID, b.ID, 3); err != nil {
		t.Fatalf("MarkRead(b): %v", err)
	}
	if _, err := env.db.MarkRead(ctx, chatID, c.ID, 7); err != nil {
		t.Fatalf("MarkRead(c): %v", err)
	}

	// "Read by the chat" is the max across the other members: if anyone in the
	// group has read it, the caller's own message shows a read tick.
	delivered, read, err := env.db.PeerReadState(ctx, chatID, a.ID)
	if err != nil {
		t.Fatalf("PeerReadState: %v", err)
	}
	if read != 7 {
		t.Fatalf("PeerReadState read = %d, want 7 (the furthest member)", read)
	}
	if delivered != 0 {
		t.Fatalf("PeerReadState delivered = %d, want 0 (nobody marked delivered)", delivered)
	}
}

// Saved Messages has exactly one member, so there is no peer at all. That must
// read as "nobody else has read anything", not as an error: the aggregate always
// returns one row and the client seeds 0,0.
func TestPeerReadStateLoneMemberIsZeroNotAnError(t *testing.T) {
	env := infra(t)
	a := env.newUser(t)
	saved, _, err := env.db.GetOrCreateSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("GetOrCreateSaved: %v", err)
	}
	delivered, read, err := env.db.PeerReadState(ctx, saved.ID, a.ID)
	if err != nil {
		t.Fatalf("PeerReadState (saved): %v", err)
	}
	if delivered != 0 || read != 0 {
		t.Fatalf("PeerReadState (saved) = (%d, %d), want (0, 0)", delivered, read)
	}
}

func TestPeerWatermarksServiceRejectsNonMembers(t *testing.T) {
	env := infra(t)
	a, b, stranger := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	env.sendN(t, chatID, a.ID, 10)

	// A non-member is refused, and the service reports it as "not found" rather
	// than "forbidden" so the endpoint cannot be used to probe which chat ids
	// exist. Matches MarkRead/MarkDelivered.
	if _, _, err := env.messages.PeerWatermarks(ctx, chatID, stranger.ID); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("PeerWatermarks as stranger: err = %v, want ErrNotFound", err)
	}

	// A member gets the peer's watermarks, and the service's own state stays
	// independent of the observer's.
	if _, err := env.db.MarkRead(ctx, chatID, b.ID, 6); err != nil {
		t.Fatalf("MarkRead(b): %v", err)
	}
	delivered, read, err := env.messages.PeerWatermarks(ctx, chatID, a.ID)
	if err != nil {
		t.Fatalf("PeerWatermarks: %v", err)
	}
	if delivered != 0 || read != 6 {
		t.Fatalf("PeerWatermarks = (%d, %d), want (0, 6)", delivered, read)
	}
}

// TestSendLocationEndToEnd walks a location all the way to a stored row.
//
// resolveContent had no Location case, so the send was refused as "empty
// content" while marshalContent, kindFromRow and the LocationBubble all handled
// the kind correctly. Every layer around the break was ready, which is why the
// gap was invisible until the send path itself was read. This asserts the row
// lands with kind "location" and the coordinates survive the round trip.
func TestSendLocationEndToEnd(t *testing.T) {
	env := infra(t)
	a := env.newUser(t)
	b := env.newUser(t)
	chatID := env.newDirect(t, a, b)

	sent, created, err := env.messages.Send(ctx, a.ID, &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: uuid.NewString(),
		Content: &rpc.MessageContent{
			Type: &rpc.MessageContent_Location{
				Location: &rpc.LocationContent{Latitude: 51.5074, Longitude: -0.1278, Name: "London"},
			},
		},
	})
	if err != nil {
		t.Fatalf("Send location: %v", err)
	}
	if !created {
		t.Fatalf("Send reported not created; idempotency should not apply to a fresh client_message_id")
	}
	if got := sent.GetKind(); got != rpc.MessageKind_MESSAGE_KIND_LOCATION {
		t.Fatalf("wire kind = %v, want LOCATION", got)
	}
	loc := sent.GetContent().GetLocation()
	if loc == nil {
		t.Fatalf("message has no location content: %+v", sent.GetContent())
	}
	if loc.GetLatitude() != 51.5074 || loc.GetLongitude() != -0.1278 || loc.GetName() != "London" {
		t.Fatalf("coordinates mangled in flight: %+v", loc)
	}

	// The peer must see the same row, and the stored kind is what the bubble
	// dispatch keys off, so assert the column rather than only the projection.
	rows, err := env.db.ListMessagesBefore(ctx, chatID, 999, 100)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var found bool
	for _, r := range rows {
		if r.ID == sent.GetId() {
			found = true
			if r.Kind != "location" {
				t.Fatalf("stored kind = %q, want location", r.Kind)
			}
			if !strings.Contains(string(r.Content), "London") {
				t.Fatalf("stored content lost the name: %s", r.Content)
			}
		}
	}
	if !found {
		t.Fatalf("no stored row for %s", sent.GetId())
	}
}
