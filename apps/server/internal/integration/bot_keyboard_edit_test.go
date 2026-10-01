//go:build integration

package integration

// A bot answering an inline keyboard by editing the message the buttons are on.
//
// The unit tests prove the content rules; these prove the authorisation rule,
// which is the only thing that could make this a privilege escalation. The
// endpoint a bot can reach is "edit a message I sent", and the failure mode to
// guard against is that widening the route quietly widened it to "edit any
// message", because CanEdit is CanDelete and a bot in a moderated channel can
// already delete other people's messages.

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/bots"
	"bloom/server/internal/messages"
	"bloom/server/internal/perms"
	"bloom/server/internal/rpc"
)

// kbContent is a keyboard the bot is about to ask a question with.
func kbContent(text string, rows [][]*rpc.KeyboardButton) *rpc.MessageContent {
	kr := make([]*rpc.KeyboardRow, 0, len(rows))
	for _, buttons := range rows {
		kr = append(kr, &rpc.KeyboardRow{Buttons: buttons})
	}
	return &rpc.MessageContent{Type: &rpc.MessageContent_InlineKeyboard{
		InlineKeyboard: &rpc.InlineKeyboardContent{
			Text:           &rpc.TextContent{Text: text},
			InlineKeyboard: kr,
		},
	}}
}

func kbButton(label, data string) *rpc.KeyboardButton {
	return &rpc.KeyboardButton{Text: label, CallbackData: data}
}

// A tap rewrites the keyboard in place. The point of the feature is that the
// answer replaces the question in the same bubble, so the message count must not
// move: a bot that posted instead would pass a content assertion and fail this.
func TestABotCanEditItsOwnKeyboardMessage(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	asked, err := e.bots.Send(ctx, pub.UserID, bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: uuid.NewString(),
		Content: kbContent("Pick one", [][]*rpc.KeyboardButton{
			{kbButton("Yes", "yes"), kbButton("No", "no")},
		}),
	})
	if err != nil {
		t.Fatalf("send keyboard: %v", err)
	}
	before := e.messageCount(t, chat)

	answered, err := e.bots.Edit(ctx, pub.UserID, chat, asked.GetId(), kbContent("You picked Yes", [][]*rpc.KeyboardButton{
		{kbButton("Pick another", "again"), kbButton("Done", "done")},
	}))
	if err != nil {
		t.Fatalf("edit keyboard: %v", err)
	}
	if answered.GetId() != asked.GetId() {
		t.Errorf("edit produced a new message %s, want the same %s", answered.GetId(), asked.GetId())
	}
	if got := answered.GetContent().GetInlineKeyboard().GetText().GetText(); got != "You picked Yes" {
		t.Errorf("text after edit = %q, want %q", got, "You picked Yes")
	}
	if n := e.messageCount(t, chat); n != before {
		t.Errorf("message count = %d, want it unchanged at %d; the edit appended instead of replacing", n, before)
	}
}

// The whole security argument: the bot can rewrite its own message, and nothing
// else. can_delete_others is granted on purpose, because that is the permission
// that would leak if this route used the ordinary Edit -- and it must still not
// help here.
func TestABotCannotEditAMessageItDidNotSend(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	peer := e.newUser(t)
	// A group, not a direct chat: granting an override requires role authority,
	// and a direct chat has none to grant with. The point of the test is that
	// the permission was genuinely held, so the grant has to be a real one.
	chat := e.groupWith(t, owner.ID, peer.ID).ID
	pub, _ := e.newBot(t, owner.ID, chat)

	// The owner's message, which the bot must not be able to rewrite.
	theirs, _, err := e.messages.Send(ctx, owner.ID, textReq(chat, uuid.NewString(), "owner speaks"))
	if err != nil {
		t.Fatalf("owner send: %v", err)
	}

	// The permission that would make the ordinary Edit path allow this, kept
	// alongside can_post because a grant that drops can_post is a revoke and the
	// store refuses to leave a bot mute.
	e.setPerms(t, chat, owner.ID, pub.UserID,
		[]string{string(perms.CanPost), string(perms.CanDeleteOthers)}, nil)

	// Prove the grant is real before relying on it: a bot that cannot delete
	// others either would make the refusal below prove nothing.
	authz, err := e.db.MemberAuthz(ctx, pub.UserID, chat)
	if err != nil {
		t.Fatalf("MemberAuthz: %v", err)
	}
	if !perms.EffectiveFromKeys(authz.Kind, perms.Role(authz.Role), authz.Grant, authz.Revoke).
		Has(perms.CanDeleteOthers) {
		t.Fatalf("the bot does not actually hold can_delete_others, so this test would be vacuous")
	}

	_, err = e.bots.Edit(ctx, pub.UserID, chat, theirs.GetId(),
		&rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "bot spoke for you"}}})
	if !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("bot edited another user's message: err = %v, want ErrForbidden", err)
	}

	// And the owner's words are still the owner's words, not merely "an error
	// was returned": a refusal that still wrote would be worse than none.
	msgs, _, err := e.messages.Difference(ctx, chat, 0, 100, owner.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, m := range msgs {
		if m.GetId() != theirs.GetId() {
			continue
		}
		if got := m.GetContent().GetText().GetText(); got != "owner speaks" {
			t.Errorf("the refused edit changed the message to %q", got)
		}
		return
	}
	t.Error("the owner's message is gone, want it untouched")
}

// Dropping the buttons is how a bot retires a menu. If this were refused, a bot
// would be able to show a keyboard but never take it down, leaving a menu
// attached to a question that has already been answered.
func TestABotCanRetireItsKeyboardBackToPlainText(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	asked, err := e.bots.Send(ctx, pub.UserID, bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: uuid.NewString(),
		Content: kbContent("Pick one", [][]*rpc.KeyboardButton{
			{kbButton("Yes", "yes")},
		}),
	})
	if err != nil {
		t.Fatalf("send keyboard: %v", err)
	}

	retired, err := e.bots.Edit(ctx, pub.UserID, chat, asked.GetId(),
		&rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "Sorted."}}})
	if err != nil {
		t.Fatalf("retire keyboard: %v", err)
	}
	if got := retired.GetContent().GetText().GetText(); got != "Sorted." {
		t.Errorf("text = %q, want %q", got, "Sorted.")
	}
	if retired.GetContent().GetInlineKeyboard() != nil {
		t.Error("the keyboard survived being retired")
	}
}

// A bot that has been removed from a conversation can no longer edit in it. The
// narrow ownership rule is not a membership rule: sending checks membership on
// every call, and editing has to as well, or removal would leave a revoked bot
// able to keep rewriting whatever it said before it left.
func TestARemovedBotCannotEdit(t *testing.T) {
	e := globalTestEnv
	owner := e.newUser(t)
	chat := e.newDirect(t, owner, e.newUser(t))
	pub, _ := e.newBot(t, owner.ID, chat)

	said, err := e.bots.Send(ctx, pub.UserID, bots.SendRequest{
		ConversationID:  chat,
		ClientMessageID: uuid.NewString(),
		Content:         &rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "hello"}}},
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if err := e.bots.RemoveFromChat(ctx, owner.ID, chat, pub.UserID); err != nil {
		t.Fatalf("RemoveFromChat: %v", err)
	}
	_, err = e.bots.Edit(ctx, pub.UserID, chat, said.GetId(),
		&rpc.MessageContent{Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: "still here"}}})
	if err == nil {
		t.Fatal("a removed bot edited a message, want a refusal")
	}
	if !errors.Is(err, messages.ErrForbidden) && !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("err = %v, want a membership refusal", err)
	}
}
