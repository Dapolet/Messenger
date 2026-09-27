//go:build integration

package integration

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
)

// textContent is a minimal editable text payload for Edit.
func textContent(text string) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: text}},
	}
}

// TestMessageOpsRejectNonMember is the authorization regression guard for
// messages.Service.requireMember.
//
// The service is the shared chokepoint for every conversation-scoped message
// operation, and the two transports authorize differently: the HTTP handlers
// check Chats.Access on each request, but the WebSocket gateway authorizes from
// the chatIDs snapshot taken at connect time and never refreshes it. Without a
// live check inside the service, a stale snapshot (or any future caller that
// forgets the handler-level check) would let a non-member read and mutate a
// thread. Each operation here must refuse, and must refuse indistinguishably
// from "no such conversation" so the error does not confirm the chat exists.
func TestMessageOpsRejectNonMember(t *testing.T) {
	env := infra(t)
	member, peer, stranger := env.newUser(t), env.newUser(t), env.newUser(t)

	// The conversation holds `member` and `peer` only; `stranger` is a fully
	// authenticated user who has no relationship to this thread.
	chatID := env.newDirect(t, member, peer)
	msg, _, err := env.messages.Send(ctx, member.ID, textReq(chatID, uuid.NewString(), "private"))
	if err != nil {
		t.Fatalf("Send as member: %v", err)
	}
	pollMsg := sendPoll(t, env, chatID, member.ID, "lunch?", false, "tacos", "ramen")

	// Sanity: the stranger really is outside the conversation.
	ok, err := env.db.IsMember(ctx, stranger.ID, chatID)
	if err != nil {
		t.Fatalf("IsMember: %v", err)
	}
	if ok {
		t.Fatal("stranger must not be a member of the target conversation")
	}

	cases := []struct {
		name string
		run  func() error
	}{
		{"Send", func() error {
			_, _, err := env.messages.Send(ctx, stranger.ID, textReq(chatID, uuid.NewString(), "intrusion"))
			return err
		}},
		{"Edit", func() error {
			_, err := env.messages.Edit(ctx, stranger.ID, chatID, msg.Id, textContent("tampered"))
			return err
		}},
		{"DeleteForEveryone", func() error {
			_, err := env.messages.DeleteForEveryone(ctx, stranger.ID, chatID, msg.Id)
			return err
		}},
		{"MarkRead", func() error {
			_, err := env.messages.MarkRead(ctx, stranger.ID, chatID, 99)
			return err
		}},
		{"MarkDelivered", func() error {
			_, err := env.messages.MarkDelivered(ctx, stranger.ID, chatID, 99)
			return err
		}},
		{"React", func() error {
			_, err := env.messages.React(ctx, stranger.ID, chatID, msg.Id, "fire", false)
			return err
		}},
		{"Pin", func() error {
			_, err := env.messages.Pin(ctx, stranger.ID, chatID, msg.Id)
			return err
		}},
		{"Unpin", func() error {
			return env.messages.Unpin(ctx, stranger.ID, chatID)
		}},
		{"Vote", func() error {
			_, err := env.messages.Vote(ctx, stranger.ID, chatID, pollMsg.Id, 1, false)
			return err
		}},
		{"ClosePollMessage", func() error {
			_, err := env.messages.ClosePollMessage(ctx, stranger.ID, chatID, pollMsg.Id)
			return err
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil {
				t.Fatalf("%s by a non-member succeeded, want refusal", tc.name)
			}
			// ErrNotFound, not a distinct forbidden error: the response must not
			// reveal that the conversation exists.
			if !errors.Is(err, messages.ErrNotFound) {
				t.Fatalf("%s error = %v, want ErrNotFound", tc.name, err)
			}
		})
	}

	// Nothing above mutated the thread: the member still owns their message and
	// it is neither tombstoned nor pinned by the stranger.
	row, err := env.db.MessageByID(ctx, chatID, msg.Id)
	if err != nil {
		t.Fatalf("MessageByID: %v", err)
	}
	if row.DeletedAt != nil {
		t.Fatal("non-member DeleteForEveryone tombstoned the message")
	}
	if row.SenderID != member.ID {
		t.Fatalf("sender = %s, want the member %s", row.SenderID, member.ID)
	}
	if pinned, err := env.messages.IsPinned(ctx, chatID, msg.Id); err != nil || pinned {
		t.Fatalf("non-member Pin took effect (pinned=%v err=%v)", pinned, err)
	}

	// The poll must be untouched: a non-member's Vote must not have registered,
	// and their ClosePollMessage must not have frozen it.
	votes, err := env.db.PollVotesForMessages(ctx, chatID, []string{pollMsg.Id}, member.ID)
	if err != nil {
		t.Fatalf("PollVotesForMessages: %v", err)
	}
	if v, ok := votes[pollMsg.Id]; ok {
		for opt, n := range v.ByOption {
			if n != 0 {
				t.Fatalf("non-member Vote registered %d votes on option %d", n, opt)
			}
		}
		if v.Total != 0 {
			t.Fatalf("poll total = %d, want 0", v.Total)
		}
	}
	// A real member can still vote, which is only possible if the poll is open.
	if _, err := env.messages.Vote(ctx, member.ID, chatID, pollMsg.Id, 1, false); err != nil {
		t.Fatalf("member Vote after non-member ClosePollMessage: %v", err)
	}
}

// TestMemberMessageOpsStillWork guards against over-blocking: the membership
// check must not break the normal path for a real member, and ownership rules
// must still apply on top of membership.
func TestMemberMessageOpsStillWork(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg, _, err := env.messages.Send(ctx, b.ID, textReq(chatID, uuid.NewString(), "hi"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if _, err := env.messages.React(ctx, b.ID, chatID, msg.Id, "+1", false); err != nil {
		t.Fatalf("React: %v", err)
	}
	if _, err := env.messages.Pin(ctx, b.ID, chatID, msg.Id); err != nil {
		t.Fatalf("Pin: %v", err)
	}
	if _, err := env.messages.MarkRead(ctx, a.ID, chatID, int64(msg.Seq)); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	if _, err := env.messages.MarkDelivered(ctx, a.ID, chatID, int64(msg.Seq)); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}
	// Membership is necessary but not sufficient: an ordinary member may not
	// edit another member's message, because holding no moderation permission
	// is what stops them.
	if _, err := env.messages.Edit(ctx, a.ID, chatID, msg.Id, textContent("nope")); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("Edit of another member's message = %v, want ErrForbidden", err)
	}
	if _, err := env.messages.Edit(ctx, b.ID, chatID, msg.Id, textContent("yes")); err != nil {
		t.Fatalf("Edit of own message: %v", err)
	}
	if err := env.messages.Unpin(ctx, a.ID, chatID); err != nil {
		t.Fatalf("Unpin: %v", err)
	}

	// Saved Messages is a single-member conversation, so its owner must pass
	// the same check.
	saved, err := env.chats.StartSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("StartSaved: %v", err)
	}
	if _, _, err := env.messages.Send(ctx, a.ID, textReq(saved.ID, uuid.NewString(), "note")); err != nil {
		t.Fatalf("Send to own saved chat: %v", err)
	}
	if _, err := env.messages.MarkRead(ctx, a.ID, saved.ID, 1); err != nil {
		t.Fatalf("MarkRead own saved chat: %v", err)
	}
}

// TestSendRejectsUnknownChat confirms a well-formed id belonging to nobody is
// refused the same way, and that the membership check runs after input
// validation rather than replacing it.
func TestSendRejectsUnknownChat(t *testing.T) {
	env := infra(t)
	a := env.newUser(t)

	if _, _, err := env.messages.Send(ctx, a.ID, textReq(uuid.NewString(), uuid.NewString(), "x")); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Send to unknown chat = %v, want ErrNotFound", err)
	}
	// Malformed client_message_id is still an input error, not a not-found:
	// requireMember must not have displaced the existing validation order.
	_, _, err := env.messages.Send(ctx, a.ID, textReq(uuid.NewString(), "not-a-uuid", "x"))
	if !errors.Is(err, messages.ErrInvalid) {
		t.Fatalf("Send with malformed client id = %v, want ErrInvalid", err)
	}
}
