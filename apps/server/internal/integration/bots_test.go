//go:build integration

package integration

// Bots against the real database and Redis.
//
// The properties here are the ones that pass a happy-path test and fail in
// production. A bot that is created, added to a channel and sent one message
// proves almost nothing; what matters is that the bot's own messages cannot
// resurrect it, that a stranger cannot steer it into someone else's channel, that
// the channel's can_post grant cannot be quietly withdrawn out from under it, and
// that a command delivered to a bot does not come straight back.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"bloom/server/internal/bots"
	"bloom/server/internal/messages"
	"bloom/server/internal/perms"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

// botUsername mints a username in the alphabet the validator accepts: a uuid
// carries hyphens, which are not in it.
func botUsername() string {
	return "bot_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
}

// newBot registers a bot owned by owner and adds it to chatID, returning the
// bot's public view and its one-and-only token.
func (e *testEnv) newBot(t *testing.T, ownerID, chatID string) (*store.Public, string) {
	t.Helper()
	pub, token, err := e.bots.Register(ctx, ownerID, bots.RegisterInput{
		Username: botUsername(),
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := e.bots.AddToChat(ctx, ownerID, chatID, pub.UserID); err != nil {
		t.Fatalf("AddToChat: %v", err)
	}
	return pub, token
}

// drainUpdates pulls whatever is queued for a bot without long-polling.
func (e *testEnv) drainUpdates(t *testing.T, botUserID string) []bots.Update {
	t.Helper()
	var out []bots.Update
	for {
		got, err := e.bots.GetUpdates(ctx, botUserID, 10*time.Millisecond)
		if err != nil {
			t.Fatalf("GetUpdates: %v", err)
		}
		if len(got) == 0 {
			return out
		}
		out = append(out, got...)
	}
}

// A bot's token authenticates, and rotating it retires the old one.
func TestBotTokenAuthenticatesAndRotationRetiresTheOldOne(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, token := e.newBot(t, owner.ID, chat)

	bot, err := e.bots.Authenticate(ctx, token)
	if err != nil {
		t.Fatalf("Authenticate with the issued token: %v", err)
	}
	if bot.UserID != pub.UserID {
		t.Fatalf("authenticated as %s, want %s", bot.UserID, pub.UserID)
	}

	rotated, err := e.bots.RotateToken(ctx, owner.ID, pub.UserID)
	if err != nil {
		t.Fatalf("RotateToken: %v", err)
	}
	if rotated == token {
		t.Fatal("rotation returned the same token")
	}
	if _, err := e.bots.Authenticate(ctx, token); err == nil {
		t.Error("the pre-rotation token still authenticates")
	}
	if _, err := e.bots.Authenticate(ctx, rotated); err != nil {
		t.Errorf("the rotated token does not authenticate: %v", err)
	}
}

// Nobody but the owner may rotate, delete or reconfigure a bot.
func TestBotOwnershipIsEnforced(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	stranger := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	if _, err := e.bots.RotateToken(ctx, stranger.ID, pub.UserID); !errors.Is(err, bots.ErrNotFound) {
		t.Errorf("a stranger rotating a bot = %v, want ErrNotFound", err)
	}
	if _, err := e.bots.SetWebhook(ctx, stranger.ID, pub.UserID, "https://example.com/hook"); !errors.Is(err, bots.ErrNotFound) {
		t.Errorf("a stranger setting a webhook = %v, want ErrNotFound", err)
	}
	if err := e.bots.Delete(ctx, stranger.ID, pub.UserID); !errors.Is(err, bots.ErrNotFound) {
		t.Errorf("a stranger deleting a bot = %v, want ErrNotFound", err)
	}
	if _, err := e.bots.Get(ctx, owner.ID, pub.UserID); err != nil {
		t.Errorf("the bot was removed by a stranger: %v", err)
	}
}

// Owning a bot is not permission over a conversation. This is the hole that lets
// anyone with a bot of their own put it into someone else's channel.
func TestAddToChatRequiresAuthorityOverTheConversation(t *testing.T) {
	e := globalTestEnv
	stranger := e.newUser(t)
	victim := e.newUser(t)

	victimsChannel := e.channelWith(t, victim.ID)
	// The stranger owns a bot of their own, so the only thing that can refuse them
	// is the conversation check.
	strangersBot, _ := e.newBot(t, stranger.ID, e.newDirect(t, stranger, e.newUser(t)))

	if err := e.bots.AddToChat(ctx, stranger.ID, victimsChannel.ID, strangersBot.UserID); !errors.Is(err, bots.ErrNotMember) {
		t.Errorf("a non-member adding a bot = %v, want ErrNotMember", err)
	}
	if err := e.bots.RemoveFromChat(ctx, stranger.ID, victimsChannel.ID, strangersBot.UserID); !errors.Is(err, bots.ErrNotMember) {
		t.Errorf("a non-member removing a bot = %v, want ErrNotMember", err)
	}

	members, err := e.db.BotMembersInChat(ctx, victimsChannel.ID)
	if err != nil {
		t.Fatalf("BotMembersInChat: %v", err)
	}
	if len(members) != 0 {
		t.Errorf("the stranger's bot joined the channel anyway: %+v", members)
	}
}

// A plain member of a channel may not place or remove a bot, and the refusal has
// to read as a permission problem rather than a bad credential — a 401 would send
// the client looking for a session problem it does not have.
func TestAPlainMemberCannotPlaceOrRemoveABot(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	plain := e.newUser(t)
	channel := e.channelWith(t, owner.ID, plain.ID)
	pub, _ := e.newBot(t, owner.ID, channel.ID)

	if err := e.bots.AddToChat(ctx, plain.ID, channel.ID, pub.UserID); !errors.Is(err, bots.ErrForbidden) {
		t.Errorf("a plain member adding a bot = %v, want ErrForbidden", err)
	}
	if err := e.bots.RemoveFromChat(ctx, plain.ID, channel.ID, pub.UserID); !errors.Is(err, bots.ErrForbidden) {
		t.Errorf("a plain member removing a bot = %v, want ErrForbidden", err)
	}
	// Still there, because both attempts were refused.
	members, err := e.db.BotMembersInChat(ctx, channel.ID)
	if err != nil {
		t.Fatalf("BotMembersInChat: %v", err)
	}
	if len(members) != 1 {
		t.Errorf("bot members = %+v, want the bot to have survived both refusals", members)
	}
}

// A bot added to a channel is granted can_post, and the grant cannot be withdrawn
// while it is a member.
func TestBotChannelGrantIsHeldForAsLongAsTheBotIsAMember(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	channel := e.channelWith(t, owner.ID)
	pub, _ := e.newBot(t, owner.ID, channel.ID)

	authz, err := e.db.MemberAuthz(ctx, pub.UserID, channel.ID)
	if err != nil {
		t.Fatalf("MemberAuthz: %v", err)
	}
	set := perms.EffectiveFromKeys(authz.Kind, perms.Role(authz.Role), authz.Grant, authz.Revoke)
	if !set.Has(perms.CanPost) {
		t.Errorf("effective perms = %+v, want can_post", set)
	}

	// Withdrawing the grant, by either route, must be refused by the database.
	if _, err := e.db.Pool.Exec(ctx,
		`update conversation_member_permissions set grant_perms = '{}'
		 where conversation_id = $1::uuid and user_id = $2::uuid`,
		channel.ID, pub.UserID); err == nil {
		t.Error("removing can_post from the grant succeeded, want a refusal")
	}
	if _, err := e.db.Pool.Exec(ctx,
		`update conversation_member_permissions set revoke_perms = '{can_post}'
		 where conversation_id = $1::uuid and user_id = $2::uuid`,
		channel.ID, pub.UserID); err == nil {
		t.Error("adding a can_post revoke succeeded, want a refusal")
	}

	// Removal is the supported way to take it away, and it has to work.
	if err := e.bots.RemoveFromChat(ctx, owner.ID, channel.ID, pub.UserID); err != nil {
		t.Fatalf("RemoveFromChat: %v", err)
	}
	members, err := e.db.BotMembersInChat(ctx, channel.ID)
	if err != nil {
		t.Fatalf("BotMembersInChat: %v", err)
	}
	if len(members) != 0 {
		t.Errorf("bot still dispatched to after removal: %+v", members)
	}
}

// A bot send must carry the caller's own client_message_id, because that is what
// makes a retried webhook one message instead of two.
func TestBotSendRequiresTheCallersOwnClientMessageID(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	_, err := e.bots.Send(ctx, pub.UserID, bots.SendRequest{
		ConversationID: chat,
		Content:        &rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "hi"}}},
	})
	if !errors.Is(err, bots.ErrInvalid) {
		t.Fatalf("a bot send with no client id = %v, want ErrInvalid", err)
	}

	// With one, the same request twice is one message.
	cid := uuid.NewString()
	req := bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: cid,
		Content:         &rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "hi"}}},
	}
	first, err := e.bots.Send(ctx, pub.UserID, req)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	second, err := e.bots.Send(ctx, pub.UserID, req)
	if err != nil {
		t.Fatalf("Send retry: %v", err)
	}
	if first.GetId() != second.GetId() {
		t.Errorf("retry created a second message: %s then %s", first.GetId(), second.GetId())
	}
}

// A slash command reaches the bot's queue, and a message that is not a command
// never does.
func TestSlashCommandReachesTheBotAndProseDoesNot(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	// Prose first: this is the case that must not cost anything.
	if _, _, err := e.messages.Send(ctx, owner.ID, textReq(chat, uuid.NewString(), "just talking")); err != nil {
		t.Fatalf("Send prose: %v", err)
	}
	waitFor(t, func() bool { return len(e.drainUpdates(t, pub.UserID)) == 0 },
		"a non-command message was delivered to a bot")

	if _, _, err := e.messages.Send(ctx, owner.ID, textReq(chat, uuid.NewString(), "/ping")); err != nil {
		t.Fatalf("Send command: %v", err)
	}
	var updates []bots.Update
	waitFor(t, func() bool {
		updates = e.drainUpdates(t, pub.UserID)
		return len(updates) > 0
	}, "the command never reached the bot queue")

	u := updates[0]
	if u.UpdateID != "msg:"+u.MessageID {
		t.Errorf("update id = %q, want it derived from the message", u.UpdateID)
	}
	if u.Text != "/ping" {
		t.Errorf("update text = %q, want %q", u.Text, "/ping")
	}
	if u.UserID != owner.ID {
		t.Errorf("update user = %q, want the sender %q", u.UserID, owner.ID)
	}
}

// A bot's own slash-prefixed reply must not be dispatched at all. The trigger is
// the bot's membership, not who typed, so without this check one reply is enough
// to start a loop that only ends when a queue overflows.
func TestABotReplyDoesNotFeedBackIntoTheBotQueue(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, token := e.newBot(t, owner.ID, chat)

	if _, err := e.bots.Send(ctx, pub.UserID, bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: uuid.NewString(),
		Content:         &rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "/echo"}}},
	}); err != nil {
		t.Fatalf("bot send: %v", err)
	}
	_ = token

	// Give the pool a moment to do the wrong thing.
	time.Sleep(250 * time.Millisecond)
	if got := e.drainUpdates(t, pub.UserID); len(got) != 0 {
		t.Errorf("the bot's own command was delivered back to it: %+v", got)
	}
}

// Two bots in one conversation must not be able to generate traffic for each
// other. Excluding only the sender would stop a bot hearing itself while leaving
// the pair free to bounce a leading slash back and forth until a queue overflows,
// which is the loop that actually runs away.
func TestTwoBotsCannotRelayCommandsToEachOther(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	first, _ := e.newBot(t, owner.ID, chat)
	second, _ := e.newBot(t, owner.ID, chat)

	if _, err := e.bots.Send(ctx, first.UserID, bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: uuid.NewString(),
		Content:         &rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "/ping"}}},
	}); err != nil {
		t.Fatalf("first bot send: %v", err)
	}

	time.Sleep(300 * time.Millisecond)
	if got := e.drainUpdates(t, first.UserID); len(got) != 0 {
		t.Errorf("the first bot heard its own command: %+v", got)
	}
	if got := e.drainUpdates(t, second.UserID); len(got) != 0 {
		t.Errorf("one bot's command was relayed to another bot: %+v", got)
	}
}

// Deleting a bot has to take the user row with it. A surviving is_bot user is a
// member of every conversation it joined, matches every is_bot query, and has no
// owner left to remove it.
func TestDeletingABotRemovesItsUserAndMemberships(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	if err := e.bots.Delete(ctx, owner.ID, pub.UserID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, err := e.db.GetUserByID(ctx, pub.UserID); err == nil {
		t.Error("the users row survived the bot's deletion")
	}
	if _, err := e.db.BotByID(ctx, pub.UserID); err == nil {
		t.Error("the bots row survived")
	}
	members, err := e.db.BotMembersInChat(ctx, chat)
	if err != nil {
		t.Fatalf("BotMembersInChat: %v", err)
	}
	if len(members) != 0 {
		t.Errorf("a deleted bot is still a dispatchable member: %+v", members)
	}
}

// A bot that has actually spoken is the case the delete has to survive, and it
// is not the same case as one that never posted.
//
// messages.sender_id is ON DELETE NO ACTION, so a users row that still has
// messages pointing at it cannot be deleted: the foreign key refuses and the
// caller sees a 500. Deleting the user alone therefore worked for a freshly
// registered bot and failed for every bot that had ever replied, which is why
// this is worth pinning separately from the test above.
//
// The dependents matter too. message_pins, message_reactions, poll_votes and
// message_keys reference message_id as a bare uuid with no foreign key at all,
// so nothing cleans them up automatically. A pin left behind would keep pointing
// at a message that is not there.
func TestDeletingABotThatHasSpokenRemovesItsMessagesAndDependents(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	peer := e.newUser(t)
	chat := e.newDirect(t, owner, peer)
	pub, _ := e.newBot(t, owner.ID, chat)

	msg, err := e.bots.Send(ctx, pub.UserID, bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: uuid.NewString(),
		Content:         &rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "echo: /ping"}}},
	})
	if err != nil {
		t.Fatalf("bot send: %v", err)
	}
	// A human reacting and pinning the bot's message is the state that leaves
	// rows behind.
	if _, err := e.messages.React(ctx, owner.ID, chat, msg.GetId(), "\U0001F44D", false); err != nil {
		t.Fatalf("React: %v", err)
	}
	if _, err := e.messages.Pin(ctx, owner.ID, chat, msg.GetId()); err != nil {
		t.Fatalf("Pin: %v", err)
	}

	// A human message in the same chat, sent before the delete, so the assertion
	// below can tell "the bot's messages went" from "the chat was emptied".
	human, _, err := e.messages.Send(ctx, owner.ID, textReq(chat, uuid.NewString(), "mine"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	if err := e.bots.Delete(ctx, owner.ID, pub.UserID); err != nil {
		t.Fatalf("deleting a bot that has posted: %v", err)
	}

	if _, err := e.db.GetUserByID(ctx, pub.UserID); err == nil {
		t.Error("the users row survived")
	}
	if _, err := e.db.MessageByID(ctx, chat, msg.GetId()); err == nil {
		t.Error("the bot's message survived, leaving a message from a user that no longer exists")
	}
	// The pin is the visible leftover: a pin row for a deleted message renders as
	// an empty entry in the pinned list.
	if _, err := e.db.PinnedMessage(ctx, chat); err == nil {
		t.Error("a pin survived for a deleted message")
	}

	// And the humans in the chat keep their own history, which is the whole
	// reason the messages are removed explicitly instead of by a cascade.
	if _, err := e.db.MessageByID(ctx, chat, human.GetId()); err != nil {
		t.Errorf("a human message did not survive the bot's deletion: %v", err)
	}
}

// A bot removed from a chat stops being dispatched to, and its token stops
// working on the next send.
func TestARemovedBotCannotPost(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	if err := e.bots.RemoveFromChat(ctx, owner.ID, chat, pub.UserID); err != nil {
		t.Fatalf("RemoveFromChat: %v", err)
	}
	_, err := e.bots.Send(ctx, pub.UserID, bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: uuid.NewString(),
		Content:         &rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "still here?"}}},
	})
	if err == nil {
		t.Fatal("a removed bot posted, want a refusal")
	}
	if !errors.Is(err, messages.ErrForbidden) && !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("err = %v, want a membership refusal", err)
	}
}

// waitFor polls until cond holds or the deadline passes, and reports the
// condition's own failure rather than a bare timeout. The dispatch pool is
// asynchronous by design, so every assertion about a bot having received
// something is a statement about eventually rather than immediately.
func waitFor(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error(msg)
}
