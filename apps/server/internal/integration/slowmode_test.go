//go:build integration

package integration

// Slow mode enforcement against the real database.
//
// Slow mode is a per-member rate limit on posting, so the interesting cases are
// all about *when* the check happens relative to the write and to other sends,
// not about whether a limit can be expressed at all. A check that runs outside
// the transaction, or after the insert, passes this test and still lets two
// simultaneous messages through in production.

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"bloom/server/internal/chats"
	"bloom/server/internal/messages"
	"bloom/server/internal/perms"
	"bloom/server/internal/rpc"
)

const testSlowMode = 30

// setSlowMode turns slow mode on (or off, at 0) as a chat admin, through the
// same UpdateGroup the PATCH endpoint uses.
func (e *testEnv) setSlowMode(t *testing.T, actorID, chatID string, seconds int) {
	t.Helper()
	if err := e.chats.UpdateGroup(ctx, actorID, chatID, nil, nil, nil, &seconds); err != nil {
		t.Fatalf("setSlowMode(%ds): %v", seconds, err)
	}
}

// backdateSend moves a member's send stamp into the past. The tests use this
// instead of sleeping for the real window, and instead of a test-only clock
// setter on the service, so the code under test is exactly the code that ships:
// the same service constructor, the same time.Now, the same SQL.
func (e *testEnv) backdateSend(t *testing.T, chatID, userID string, by time.Duration) {
	t.Helper()
	tag, err := e.db.Pool.Exec(ctx,
		`update chat_send_state set last_sent_at = last_sent_at - $3::interval
		 where conversation_id = $1::uuid and user_id = $2::uuid`,
		chatID, userID, by.String())
	if err != nil {
		t.Fatalf("backdateSend: %v", err)
	}
	if tag.RowsAffected() == 0 {
		t.Fatalf("backdateSend: no send state for %s in %s", userID, chatID)
	}
}

// textMsg builds a send with a fresh client_message_id, so two textMsg calls are
// two distinct posts rather than one post retried.
func textMsg(chatID, text string) *rpc.SendMessage {
	return textReq(chatID, uuid.NewString(), text)
}

// A member's second message inside the window must be refused, and the refusal
// must be the typed slow-mode error rather than a generic failure, because the
// client tells the difference: one schedules a retry, the other surfaces an
// error on a message that was perfectly valid.
func TestSlowModeBlocksSecondMessageInWindow(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)

	if _, created, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "first")); err != nil || !created {
		t.Fatalf("first Send: created=%v err=%v, want a created message", created, err)
	}

	_, _, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "too soon"))
	if err == nil {
		t.Fatal("second Send inside the window was allowed; want ErrSlowMode")
	}
	if !errors.Is(err, messages.ErrSlowMode) {
		t.Fatalf("second Send error = %v, want ErrSlowMode", err)
	}
	var sm *messages.SlowModeError
	if !errors.As(err, &sm) {
		t.Fatalf("error %v does not carry a *SlowModeError, so the client gets no retry time", err)
	}
	if sm.RetryAfter <= 0 || sm.RetryAfter > testSlowMode*time.Second {
		t.Errorf("RetryAfter = %v, want (0, %ds]", sm.RetryAfter, testSlowMode)
	}
}

// The blocked send must leave nothing behind. A throttle that still writes the
// message and then reports the error would show the user their message, and then
// tell them it failed, and the retry would post it twice.
func TestSlowModeBlockedSendWritesNothing(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)

	env.messages.Send(ctx, member.ID, textMsg(chat.ID, "first"))
	before := env.messageCount(t, chat.ID)

	if _, _, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "too soon")); err == nil {
		t.Fatal("second Send was allowed; want ErrSlowMode")
	}
	if after := env.messageCount(t, chat.ID); after != before {
		t.Errorf("message count moved from %d to %d across a refused send", before, after)
	}
	// The refusal must also not extend the member's window, or a client retrying
	// on a timer would keep pushing its own next-allowed time out.
	stampBefore, err := env.db.LastSentAt(ctx, chat.ID, member.ID)
	if err != nil {
		t.Fatalf("LastSentAt: %v", err)
	}
	if _, _, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "still too soon")); !errors.Is(err, messages.ErrSlowMode) {
		t.Fatalf("a third immediate Send returned %v, want ErrSlowMode", err)
	}
	stampAfter, err := env.db.LastSentAt(ctx, chat.ID, member.ID)
	if err != nil {
		t.Fatalf("LastSentAt: %v", err)
	}
	if !stampBefore.Equal(*stampAfter) {
		t.Errorf("send stamp moved across refused sends: %v -> %v", stampBefore, stampAfter)
	}
}

// Once the window has passed, the member posts again. This is the case a
// comparison written as "at most" instead of "less than" would break at exactly
// the boundary, so the elapsed time is set just past it.
func TestSlowModeAllowsSendAfterWindow(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)

	env.messages.Send(ctx, member.ID, textMsg(chat.ID, "first"))
	env.backdateSend(t, chat.ID, member.ID, time.Duration(testSlowMode+1)*time.Second)

	if _, created, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "later")); err != nil || !created {
		t.Fatalf("Send after the window: created=%v err=%v, want a created message", created, err)
	}
}

// Slow mode is per member, not per chat. A busy chat must not stop a second
// member from replying, or a conversation with one fast typist would lock
// everybody else out of the group.
func TestSlowModeIsPerMember(t *testing.T) {
	env := infra(t)
	owner, fast, slow := env.newUser(t), env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, fast.ID, slow.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)

	env.messages.Send(ctx, fast.ID, textMsg(chat.ID, "first"))
	if _, created, err := env.messages.Send(ctx, slow.ID, textMsg(chat.ID, "hello")); err != nil || !created {
		t.Fatalf("unrelated member blocked by another member's send: created=%v err=%v", created, err)
	}
}

// A holder of CanEditChat is exempt. The permission that governs slow mode is
// the permission to turn it off, so a moderator is never governed by a setting
// they control.
func TestSlowModeExemptsCanEditChat(t *testing.T) {
	env := infra(t)
	owner, admin, member := env.newUser(t), env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, admin.ID, member.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)

	env.setRole(t, chat.ID, owner.ID, admin.ID, "admin")
	env.setPerms(t, chat.ID, owner.ID, admin.ID, []string{string(perms.CanEditChat)}, nil)
	env.messages.Send(ctx, member.ID, textMsg(chat.ID, "first"))

	for i, who := range []string{owner.ID, admin.ID} {
		if _, created, err := env.messages.Send(ctx, who, textMsg(chat.ID, "exempt")); err != nil || !created {
			t.Errorf("exempt sender %d was throttled: created=%v err=%v", i, created, err)
		}
	}
}

// Slow mode off is the default and must not consult send state at all.
func TestSlowModeDisabledAllowsRapidSends(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)

	for i := 0; i < 5; i++ {
		if _, created, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "spam")); err != nil || !created {
			t.Fatalf("send %d with slow mode off: created=%v err=%v", i, created, err)
		}
	}
}

// An idempotent retry of a message the server already accepted must succeed even
// though the sender is inside their own window. This is not a leniency: the
// retry is not a new post, and refusing it would tell the client that a message
// which is genuinely in the chat failed to send.
func TestSlowModeAllowsIdempotentRetry(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)

	msg := textMsg(chat.ID, "first")
	first, created, err := env.messages.Send(ctx, member.ID, msg)
	if err != nil || !created {
		t.Fatalf("first Send: created=%v err=%v", created, err)
	}
	again, created, err := env.messages.Send(ctx, member.ID, msg)
	if err != nil {
		t.Fatalf("idempotent retry was throttled: %v", err)
	}
	if created {
		t.Error("retry reported a new message; the original was not deduplicated")
	}
	if again.GetId() != first.GetId() {
		t.Errorf("retry returned message %s, want the original %s", again.GetId(), first.GetId())
	}
}

// The regression this whole file exists for. Two sends issued at the same instant
// by the same member, with the window freshly opened, must produce exactly one
// message: the second has to see the first's stamp, which is only true if the
// check and the stamp share a transaction that holds the conversation lock.
//
// The sends are launched together and joined, because running them in sequence
// would pass against the broken implementation and prove nothing.
func TestSlowModeSerializesConcurrentSends(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)

	const attempts = 6
	var (
		wg        sync.WaitGroup
		start     = make(chan struct{})
		mu        sync.Mutex
		succeeded int
		throttled int
	)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "race"))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, messages.ErrSlowMode):
				throttled++
			default:
				t.Errorf("unexpected send error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if succeeded != 1 {
		t.Errorf("%d of %d concurrent sends succeeded, want exactly 1", succeeded, attempts)
	}
	if throttled != attempts-1 {
		t.Errorf("throttled = %d, want %d", throttled, attempts-1)
	}
	if n := env.messageCount(t, chat.ID); n != 1 {
		t.Errorf("chat holds %d messages after %d concurrent sends, want 1", n, attempts)
	}
}

// Setting slow mode requires the permission that governs chat settings, and a
// member without it must not be able to unthrottle themselves out of a window.
func TestSetSlowModeRequiresCanEditChat(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	env.setSlowMode(t, owner.ID, chat.ID, testSlowMode)
	env.messages.Send(ctx, member.ID, textMsg(chat.ID, "first"))

	zero := 0
	err := env.chats.UpdateGroup(ctx, member.ID, chat.ID, nil, nil, nil, &zero)
	if err == nil {
		t.Fatal("a plain member disabled slow mode; want a permission failure")
	}
	if !errors.Is(err, chats.ErrForbidden) && !errors.Is(err, chats.ErrNotMember) {
		t.Fatalf("UpdateGroup error = %v, want ErrForbidden", err)
	}
	if _, _, err := env.messages.Send(ctx, member.ID, textMsg(chat.ID, "still throttled")); !errors.Is(err, messages.ErrSlowMode) {
		t.Errorf("after a forbidden change, send error = %v, want ErrSlowMode", err)
	}
}
