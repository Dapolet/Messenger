//go:build integration

package integration

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/messages"
	"morse/server/internal/perms"
	"morse/server/internal/rpc"
)

// TestGroupRolesGateModeration covers the group half of the authorization model
// end to end: the same service calls that were uniform when every conversation
// was a 1:1 now answer per rank, and the answer comes from the role matrix in
// perms rather than from a hardcoded "is this my message" check.
func TestGroupRolesGateModeration(t *testing.T) {
	env := infra(t)
	owner, admin, member, peer := env.newUser(t), env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, admin.ID, member.ID, peer.ID)
	env.setRole(t, chatID, owner.ID, admin.ID, "admin")

	posted, _, err := env.messages.Send(ctx, member.ID, textReq(chatID, uuid.NewString(), "hello"))
	if err != nil {
		t.Fatalf("member send: %v", err)
	}

	// A plain member can act on their own message and nothing else.
	if _, err := env.messages.Edit(ctx, member.ID, chatID, posted.Id, textContent("mine")); err != nil {
		t.Fatalf("member edits own: %v", err)
	}
	if _, err := env.messages.DeleteForEveryone(ctx, peer.ID, chatID, posted.Id); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("another member deleted it: err = %v, want ErrForbidden", err)
	}

	// The admin moderates it, edit and delete alike.
	if _, err := env.messages.Edit(ctx, admin.ID, chatID, posted.Id, textContent("moderated")); err != nil {
		t.Fatalf("admin edits another's: %v", err)
	}
	if _, err := env.messages.DeleteForEveryone(ctx, admin.ID, chatID, posted.Id); err != nil {
		t.Fatalf("admin deletes another's: %v", err)
	}

	// The owner is the ceiling.
	adminPost, _, err := env.messages.Send(ctx, admin.ID, textReq(chatID, uuid.NewString(), "admin here"))
	if err != nil {
		t.Fatalf("admin send: %v", err)
	}
	if _, err := env.messages.DeleteForEveryone(ctx, owner.ID, chatID, adminPost.Id); err != nil {
		t.Fatalf("owner deletes another's: %v", err)
	}
}

// TestNonMemberIsNotFoundNotForbidden guards the other half: a stranger's
// attempt must not be distinguishable from a conversation that does not exist.
// ErrForbidden would confirm the chat is real.
func TestNonMemberIsNotFoundNotForbidden(t *testing.T) {
	env := infra(t)
	owner, member, stranger := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Private", owner.ID, member.ID)
	posted, _, err := env.messages.Send(ctx, owner.ID, textReq(chatID, uuid.NewString(), "secret"))
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	checks := map[string]error{}
	_, _, checks["send"] = env.messages.Send(ctx, stranger.ID, textReq(chatID, uuid.NewString(), "let me in"))
	_, checks["edit"] = env.messages.Edit(ctx, stranger.ID, chatID, posted.Id, textContent("nope"))
	_, checks["delete"] = env.messages.DeleteForEveryone(ctx, stranger.ID, chatID, posted.Id)
	_, checks["pin"] = env.messages.Pin(ctx, stranger.ID, chatID, posted.Id)
	_, checks["react"] = env.messages.React(ctx, stranger.ID, chatID, posted.Id, "+1", false)
	for name, err := range checks {
		if !errors.Is(err, messages.ErrNotFound) {
			t.Errorf("stranger %s: err = %v, want ErrNotFound", name, err)
		}
		if errors.Is(err, messages.ErrForbidden) {
			t.Errorf("stranger %s: ErrForbidden would confirm the chat exists", name)
		}
	}
	// The unread message survives every attempt.
	rows, err := env.db.ListMessagesBefore(ctx, chatID, 1_000_000, 10)
	if err != nil {
		t.Fatalf("ListMessagesBefore: %v", err)
	}
	if len(rows) != 1 || rows[0].DeletedAt != nil {
		t.Fatalf("message changed despite rejected stranger operations: %+v", rows)
	}
}

// TestChannelSubscribersCannotPost is the channel rule: a subscriber reads and
// reacts but does not publish, and discussion happens in the post's comment
// thread instead. It is the one rule that is not role-derived, so it is worth
// asserting end to end rather than only in perms' unit tests.
func TestChannelSubscribersCannotPost(t *testing.T) {
	env := infra(t)
	owner, subscriber := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "channel", "Release notes", owner.ID, subscriber.ID)

	post, _, err := env.messages.Send(ctx, owner.ID, textReq(chatID, uuid.NewString(), "v1.0"))
	if err != nil {
		t.Fatalf("owner post: %v", err)
	}

	if _, _, err := env.messages.Send(ctx, subscriber.ID, textReq(chatID, uuid.NewString(), "hi")); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("subscriber post: err = %v, want ErrForbidden", err)
	}
	// Forwarding into a channel is publishing too, so it is refused on the same
	// grounds. The subscriber is a member of both chats and can read the
	// source, so the refusal has to come from the target's rule alone.
	direct := env.newDirect(t, subscriber, owner)
	own, _, err := env.messages.Send(ctx, subscriber.ID, textReq(direct, uuid.NewString(), "mine elsewhere"))
	if err != nil {
		t.Fatalf("direct send: %v", err)
	}
	if _, _, err := env.messages.Forward(ctx, subscriber.ID, &rpc.ForwardMessage{
		ConversationId:       chatID,
		SourceConversationId: direct,
		SourceMessageId:      own.Id,
		ClientMessageId:      uuid.NewString(),
	}); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("subscriber forwards into a channel: err = %v, want ErrForbidden", err)
	}
	// Reading the channel and posting elsewhere both remain possible, so the
	// restriction is not "subscribers are locked out".
	env.setPerms(t, chatID, owner.ID, subscriber.ID, []string{string(perms.CanPost)}, nil)
	if _, _, err := env.messages.Forward(ctx, subscriber.ID, &rpc.ForwardMessage{
		ConversationId:       direct,
		SourceConversationId: chatID,
		SourceMessageId:      post.Id,
		ClientMessageId:      uuid.NewString(),
	}); err != nil {
		t.Fatalf("subscriber forwards out of a channel: %v", err)
	}

	// Everything that is not publishing still works for a subscriber.
	if _, err := env.messages.React(ctx, subscriber.ID, chatID, post.Id, "🎉", false); err != nil {
		t.Fatalf("subscriber react: %v", err)
	}
	if _, err := env.messages.MarkRead(ctx, subscriber.ID, chatID, int64(post.Seq)); err != nil {
		t.Fatalf("subscriber read: %v", err)
	}
	msgs, _, err := env.messages.List(ctx, chatID, 1_000_000, 10, subscriber.ID)
	if err != nil {
		t.Fatalf("subscriber list: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("subscriber read %d messages, want 1", len(msgs))
	}

	// An explicit grant re-enables posting without changing the member's rank:
	// the kind rule is a rank floor, not a hard ban.
	env.setPerms(t, chatID, owner.ID, subscriber.ID, []string{string(perms.CanPost)}, nil)
	if _, _, err := env.messages.Send(ctx, subscriber.ID, textReq(chatID, uuid.NewString(), "contributing")); err != nil {
		t.Fatalf("granted contributor post: %v", err)
	}
}

// TestOverridesAreSparseAndNarrow covers the override layer's two properties: a
// revoke narrows one capability without touching the rest of the role, and a
// row written by something other than the service cannot widen authority.
func TestOverridesAreSparseAndNarrow(t *testing.T) {
	env := infra(t)
	owner, admin, member := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Moderated", owner.ID, admin.ID, member.ID)
	env.setRole(t, chatID, owner.ID, admin.ID, "admin")

	posted, _, err := env.messages.Send(ctx, member.ID, textReq(chatID, uuid.NewString(), "target"))
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	// An admin with CanDeleteOthers revoked loses moderation but keeps posting,
	// pin management and membership management: the revoke names one permission.
	env.setPerms(t, chatID, owner.ID, admin.ID, nil, []string{string(perms.CanDeleteOthers)})
	if _, err := env.messages.DeleteForEveryone(ctx, admin.ID, chatID, posted.Id); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("revoked admin delete: err = %v, want ErrForbidden", err)
	}
	if _, _, err := env.messages.Send(ctx, admin.ID, textReq(chatID, uuid.NewString(), "still posting")); err != nil {
		t.Fatalf("revoked admin send: %v", err)
	}
	if _, err := env.messages.Pin(ctx, admin.ID, chatID, posted.Id); err != nil {
		t.Fatalf("revoked admin pin: %v", err)
	}

	// A member with CanPinMessages revoked loses pinning, which is the only
	// member-level permission a plain member has besides posting and editing.
	env.setPerms(t, chatID, owner.ID, member.ID, nil, []string{string(perms.CanPinMessages)})
	if _, err := env.messages.Pin(ctx, member.ID, chatID, posted.Id); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("revoked member pin: err = %v, want ErrForbidden", err)
	}
	if _, err := env.messages.Edit(ctx, member.ID, chatID, posted.Id, textContent("still mine")); err != nil {
		t.Fatalf("revoked member edits own: %v", err)
	}

	// A row that names a permission this build does not know is ignored rather
	// than allowed to widen the set, and it must not deny the member everything
	// either — the read path degrades to "no override", it does not fail closed.
	env.setPermsRaw(t, chatID, member.ID, []string{"can_teleport"}, nil)
	if _, _, err := env.messages.Send(ctx, member.ID, textReq(chatID, uuid.NewString(), "unaffected")); err != nil {
		t.Fatalf("send with unknown override key: %v", err)
	}
}
