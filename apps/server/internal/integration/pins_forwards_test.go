//go:build integration

package integration

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
)

func TestForwardCopiesSourceWithMarker(t *testing.T) {
	env := infra(t)
	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	srcChat := env.newDirect(t, a, b)
	dstChat := env.newDirect(t, a, c)

	src, _, err := env.messages.Send(ctx, a.ID, textReq(srcChat, uuid.NewString(), "hello everyone"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	fwd := &rpc.ForwardMessage{
		ConversationId:       dstChat,
		ClientMessageId:      uuid.NewString(),
		SourceConversationId: srcChat,
		SourceMessageId:      src.Id,
	}
	copied, created, err := env.messages.Forward(ctx, a.ID, fwd)
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	if !created {
		t.Fatal("Forward created = false, want true")
	}
	if copied.Kind != rpc.MessageKind_MESSAGE_KIND_TEXT {
		t.Fatalf("forward kind = %v, want TEXT", copied.Kind)
	}
	if copied.GetContent().GetText().GetText() != "hello everyone" {
		t.Fatalf("forward text = %q, want source text", copied.GetContent().GetText().GetText())
	}
	ref := copied.GetForwardedFrom()
	if ref == nil {
		t.Fatal("forward missing forwarded_from marker")
	}
	if ref.GetConversationId() != srcChat || ref.GetMessageId() != src.Id || ref.GetSeq() != src.Seq || ref.GetSenderId() != a.ID {
		t.Fatalf("forwarded_from = %+v, want source pointers", ref)
	}

	// Re-sending the same forward resolves idempotently to the same message.
	same, created, err := env.messages.Forward(ctx, a.ID, fwd)
	if err != nil {
		t.Fatalf("Forward retry: %v", err)
	}
	if created {
		t.Fatal("Forward retry created = true, want false")
	}
	if same.Id != copied.Id || same.Seq != copied.Seq {
		t.Fatalf("Forward retry = id %s seq %d, want id %s seq %d", same.Id, same.Seq, copied.Id, copied.Seq)
	}

	// b is not in dstChat, so it cannot forward there.
	if _, _, err := env.messages.Forward(ctx, b.ID, fwd); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("b forward to unmatchable chat: err = %v, want ErrNotFound", err)
	}
	// c cannot read the source chat, so it cannot forward from it.
	fwdFrom := proto.Clone(fwd).(*rpc.ForwardMessage)
	fwdFrom.ClientMessageId = uuid.NewString()
	if _, _, err := env.messages.Forward(ctx, c.ID, fwdFrom); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("c forward from unmatchable source: err = %v, want ErrNotFound", err)
	}
	// Forwarding a tombstoned source is refused.
	if _, err := env.messages.DeleteForEveryone(ctx, a.ID, srcChat, src.Id); err != nil {
		t.Fatalf("DeleteForEveryone source: %v", err)
	}
	if _, _, err := env.messages.Forward(ctx, a.ID, fwd); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("forward deleted source: err = %v, want ErrNotFound", err)
	}

	// The forwarded copy appears in the destination conversation's list.
	list, watermark, err := env.messages.List(ctx, dstChat, 1<<30, 50, a.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if watermark != copied.Seq || len(list) != 1 {
		t.Fatalf("List watermark=%d len=%d, want %d len 1", watermark, len(list), copied.Seq)
	}
	if list[0].GetForwardedFrom().GetMessageId() != src.Id {
		t.Fatalf("listed forward lost marker: %+v", list[0].GetForwardedFrom())
	}
}

func TestPinLifecycle(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	m1, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "first"))
	if err != nil {
		t.Fatalf("Send m1: %v", err)
	}
	m2, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "second"))
	if err != nil {
		t.Fatalf("Send m2: %v", err)
	}

	// Nothing pinned initially.
	if msg, ok, err := env.messages.Pinned(ctx, a.ID, chatID); err != nil || ok || msg != nil {
		t.Fatalf("initial Pinned = (%v, %v), want (nil, false)", ok, err)
	}

	// a pins m2; the returned message carries the stamp.
	pinned, err := env.messages.Pin(ctx, a.ID, chatID, m2.Id)
	if err != nil {
		t.Fatalf("Pin(m2): %v", err)
	}
	if pinned.PinnedAt == nil || *pinned.PinnedAt == 0 || pinned.GetPinnedBy() != a.ID {
		t.Fatalf("Pin(m2) stamp = (at %v, by %q), want set by %q", pinned.PinnedAt, pinned.GetPinnedBy(), a.ID)
	}
	if ok, err := env.messages.IsPinned(ctx, chatID, m2.Id); err != nil || !ok {
		t.Fatalf("IsPinned(m2) = %v,%v, want true", ok, err)
	}
	if ok, err := env.messages.IsPinned(ctx, chatID, m1.Id); err != nil || ok {
		t.Fatalf("IsPinned(m1) = %v,%v, want false", ok, err)
	}

	// Pinned returns the message for members; list stamps it too.
	pm, ok, err := env.messages.Pinned(ctx, b.ID, chatID)
	if err != nil || !ok || pm.GetId() != m2.Id {
		t.Fatalf("Pinned = (id %v, %v) err %v, want m2", pm.GetId(), ok, err)
	}
	list, _, err := env.messages.List(ctx, chatID, 1<<30, 50, a.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var listedPinned bool
	for _, m := range list {
		if m.GetId() == m2.Id {
			listedPinned = m.GetPinnedBy() == a.ID && m.PinnedAt != nil
		}
	}
	if !listedPinned {
		t.Fatal("pinned message not stamped in list")
	}

	// Pinning a different message replaces the pin; PinnedBy reflects the pinner.
	replaced, err := env.messages.Pin(ctx, b.ID, chatID, m1.Id)
	if err != nil {
		t.Fatalf("Pin(m1): %v", err)
	}
	if replaced.GetPinnedBy() != b.ID {
		t.Fatalf("Pin(m1) by = %q, want b", replaced.GetPinnedBy())
	}
	if pm, _, _ := env.messages.Pinned(ctx, a.ID, chatID); pm.GetId() != m1.Id {
		t.Fatalf("Pinned after replace = %q, want m1", pm.GetId())
	}

	// Unpin clears the state.
	if err := env.messages.Unpin(ctx, b.ID, chatID); err != nil {
		t.Fatalf("Unpin: %v", err)
	}
	if msg, ok, err := env.messages.Pinned(ctx, a.ID, chatID); err != nil || ok || msg != nil {
		t.Fatalf("Pinned after unpin = (%v, %v), want (nil, false)", ok, err)
	}

	// Pinning a tombstoned message is refused.
	m3, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "third"))
	if err != nil {
		t.Fatalf("Send m3: %v", err)
	}
	if _, err := env.messages.DeleteForEveryone(ctx, a.ID, chatID, m3.Id); err != nil {
		t.Fatalf("DeleteForEveryone m3: %v", err)
	}
	if _, err := env.messages.Pin(ctx, a.ID, chatID, m3.Id); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Pin(tombstone) err = %v, want ErrNotFound", err)
	}
	if _, err := env.messages.Pin(ctx, a.ID, chatID, uuid.NewString()); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Pin(unknown) err = %v, want ErrNotFound", err)
	}

	// Deleting the pinned message clears the pin transparently.
	if _, err := env.messages.Pin(ctx, a.ID, chatID, m2.Id); err != nil {
		t.Fatalf("Pin(m2) before delete: %v", err)
	}
	if _, err := env.messages.DeleteForEveryone(ctx, a.ID, chatID, m2.Id); err != nil {
		t.Fatalf("DeleteForEveryone pinned m2: %v", err)
	}
	if ok, err := env.messages.IsPinned(ctx, chatID, m2.Id); err != nil || ok {
		t.Fatalf("IsPinned after deleting pinned = %v,%v, want false", ok, err)
	}
	if msg, ok, err := env.messages.Pinned(ctx, a.ID, chatID); err != nil || ok || msg != nil {
		t.Fatalf("Pinned after deleting pinned = (%v, %v), want (nil, false)", ok, err)
	}
}
