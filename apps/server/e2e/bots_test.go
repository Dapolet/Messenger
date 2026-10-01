//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
)

type botRegisterResponse struct {
	Bot struct {
		UserID   string `json:"user_id"`
		Username string `json:"username"`
	} `json:"bot"`
	Token string `json:"token"`
}

type botUpdate struct {
	UpdateID       string `json:"update_id"`
	Kind           string `json:"kind"`
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	Text           string `json:"text"`
}

type botUpdatesResponse struct {
	Updates []botUpdate `json:"updates"`
}

// registerBot creates a bot owned by the given user and returns its user id and
// its bearer token.
func registerBot(t *testing.T, s *stack, ownerToken, username string) (userID, token string) {
	t.Helper()
	res := s.request(t, http.MethodPost, "/v1/bots", ownerToken, map[string]any{
		"username": username, "display_name": "Echo",
	})
	if res.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		t.Fatalf("register bot: status %d, want 201: %s", res.StatusCode, body)
	}
	var body botRegisterResponse
	decodeJSON(t, res, &body)
	if body.Bot.UserID == "" || body.Token == "" {
		t.Fatalf("register bot: user_id %q token %q, both want non-empty", body.Bot.UserID, body.Token)
	}
	return body.Bot.UserID, body.Token
}

func newGroup(t *testing.T, s *stack, ownerToken, title string, memberIDs ...string) string {
	t.Helper()
	res := s.request(t, http.MethodPost, "/v1/chats/group", ownerToken, map[string]any{
		"title": title, "kind": "group", "member_ids": memberIDs,
	})
	var chat struct {
		ID string `json:"id"`
	}
	decodeJSON(t, res, &chat)
	return chat.ID
}

func inviteBot(t *testing.T, s *stack, ownerToken, chatID, botUserID string) {
	t.Helper()
	res := s.request(t, http.MethodPost, "/v1/chats/"+chatID+"/bots", ownerToken, map[string]any{
		"bot_user_id": botUserID,
	})
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("invite bot: status %d, want 204", res.StatusCode)
	}
}

// TestBotCanNameItselfFromItsToken: a token is opaque, so without an identity
// route a bot cannot learn its own user id until the first message it sends
// comes back. That is one step too late for a log line at startup or a health
// check, so GET /v1/bots/me answers the question from the token alone.
//
// The refusal half matters as much as the answer: naming yourself must not
// become a way to name somebody else, so a token for bot A asking about bot B
// is rejected even though both bots belong to the same owner.
func TestBotCanNameItselfFromItsToken(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "bot-me-alice-"+uuid.NewString()[:8]+"@bloom.test", "bot-me-alice-phone")
	firstID, firstToken := registerBot(t, s, alice.AccessToken, "me_"+uuid.NewString()[:8])
	secondID, secondToken := registerBot(t, s, alice.AccessToken, "me2_"+uuid.NewString()[:8])

	res := s.request(t, http.MethodGet, "/v1/bots/me", firstToken, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/bots/me: status %d, want 200", res.StatusCode)
	}
	var me struct {
		UserID   string `json:"user_id"`
		OwnerID  string `json:"owner_id"`
		Username string `json:"username"`
	}
	decodeJSON(t, res, &me)
	if me.UserID != firstID {
		t.Errorf("user_id = %q, want the token's own bot %q", me.UserID, firstID)
	}
	if me.OwnerID != alice.User.ID {
		t.Errorf("owner_id = %q, want %q", me.OwnerID, alice.User.ID)
	}
	if me.Username == "" {
		t.Error("username is empty; the token's own row should be reported")
	}

	// The second bot's token must report itself, not the first bot: /me resolves
	// from the bearer, so there is nothing to impersonate.
	other := s.request(t, http.MethodGet, "/v1/bots/me", secondToken, nil)
	var otherMe struct {
		UserID string `json:"user_id"`
	}
	decodeJSON(t, other, &otherMe)
	if otherMe.UserID != secondID {
		t.Errorf("second bot reported %q, want its own id %q", otherMe.UserID, secondID)
	}

	// And naming another bot on the self route is refused, not quietly answered
	// with the caller's own row.
	crossed := s.request(t, http.MethodGet, "/v1/bots/"+secondID, firstToken, nil)
	if crossed.StatusCode == http.StatusOK {
		t.Errorf("bot A read bot B through the self route: status 200, want a refusal")
	}
}

// TestBotTokenAloneReachesItsOwnRoutes walks the point of the /me alias: a caller
// holding nothing but a bot token names no id anywhere, long-polls updates and
// replies under that token alone, and the reply reaches the humans in the chat.
func TestBotTokenAloneReachesItsOwnRoutes(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "bot-alice-"+uuid.NewString()[:8]+"@bloom.test", "bot-alice-phone")
	bob := s.signUp(t, "bot-bob-"+uuid.NewString()[:8]+"@bloom.test", "bot-bob-phone")

	chatID := newGroup(t, s, alice.AccessToken, "bot-wire", bob.User.ID)
	botUserID, botToken := registerBot(t, s, alice.AccessToken, "echo_"+uuid.NewString()[:8])
	inviteBot(t, s, alice.AccessToken, chatID, botUserID)

	b := s.dial(t, bob.AccessToken)
	_ = b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	// Open the poll before the command is sent, which is how a bot actually runs.
	pollDone := make(chan botUpdatesResponse, 1)
	go func() {
		res := s.request(t, http.MethodGet, "/v1/bots/me/updates?timeout=5", botToken, nil)
		var body botUpdatesResponse
		decodeJSON(t, res, &body)
		pollDone <- body
	}()

	a := s.dial(t, alice.AccessToken)
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	sendText(a, "bot-cmd", chatID, "/ping")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("ack for the command missing")
	}

	var updates botUpdatesResponse
	select {
	case updates = <-pollDone:
	case <-time.After(15 * time.Second):
		t.Fatal("long-poll did not return")
	}

	var got *botUpdate
	for i := range updates.Updates {
		if updates.Updates[i].Text == "/ping" {
			got = &updates.Updates[i]
		}
	}
	if got == nil {
		t.Fatalf("no update carried the command: %+v", updates.Updates)
	}
	if got.Kind != "message" {
		t.Errorf("update kind %q, want %q", got.Kind, "message")
	}
	if got.ConversationID != chatID {
		t.Errorf("update conversation %q, want %q", got.ConversationID, chatID)
	}
	if got.UpdateID == "" || got.MessageID == "" {
		t.Errorf("update_id %q / message_id %q, both want non-empty", got.UpdateID, got.MessageID)
	}

	// The reply, again with only the token in hand. client_message_id is parsed as
	// a uuid and update_id is "msg:<uuid>" or "cb:<id>:<actor>", so it cannot be
	// used as one directly; deriving it is what keeps a redelivered update
	// collapsing into the same reply instead of posting twice.
	res := s.request(t, http.MethodPost, "/v1/bots/me/messages", botToken, map[string]any{
		"conversation_id":   chatID,
		"client_message_id": uuid.NewSHA1(uuid.NameSpaceOID, []byte(got.UpdateID)).String(),
		"content":           map[string]any{"text": map[string]any{"text": "echo: /ping"}},
	})
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("bot send: status %d, want 200", res.StatusCode)
	}

	// A 200 is not delivery: the reply has to show up for the other member.
	deadline := time.After(envelopeTimeout)
	for {
		select {
		case env := <-b.in:
			for _, m := range env.GetNewMessages().GetMessages() {
				if m.GetContent().GetText().GetText() == "echo: /ping" {
					return
				}
			}
		case <-deadline:
			t.Fatal("the bot's reply never reached the other member")
		}
	}
}

// TestOneTokenHearsEveryChatItIsIn is the property that lets a bot run without
// being told where to listen: the update queue is keyed by bot, not by
// conversation, so a token alone reaches every chat the bot belongs to and each
// update says which conversation it came from.
func TestOneTokenHearsEveryChatItIsIn(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "bot-many-alice-"+uuid.NewString()[:8]+"@bloom.test", "bot-many-alice-phone")
	botUserID, botToken := registerBot(t, s, alice.AccessToken, "many_"+uuid.NewString()[:8])

	first := newGroup(t, s, alice.AccessToken, "bot room one")
	second := newGroup(t, s, alice.AccessToken, "bot room two")
	inviteBot(t, s, alice.AccessToken, first, botUserID)
	inviteBot(t, s, alice.AccessToken, second, botUserID)

	// A third chat the bot was never added to must stay silent.
	ignored := newGroup(t, s, alice.AccessToken, "bot room three")

	a := s.dial(t, alice.AccessToken)
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	for i, chatID := range []string{first, second, ignored} {
		sendText(a, "many-"+strconv.Itoa(i), chatID, "/ping")
		if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
			t.Fatalf("ack missing for the message in %s", chatID)
		}
	}

	// One token, no conversation parameter: collect until both real rooms answer.
	// The room the bot is not in has nothing to dispatch to, so its absence is
	// what makes this a test rather than a coincidence.
	seen := map[string]string{}
	deadline := time.Now().Add(20 * time.Second)
	for len(seen) < 2 && time.Now().Before(deadline) {
		res := s.request(t, http.MethodGet, "/v1/bots/me/updates?timeout=3", botToken, nil)
		var updates botUpdatesResponse
		decodeJSON(t, res, &updates)
		for _, u := range updates.Updates {
			if u.Text == "/ping" {
				seen[u.ConversationID] = u.UpdateID
			}
		}
	}

	if _, ok := seen[first]; !ok {
		t.Errorf("no update from the first room")
	}
	if _, ok := seen[second]; !ok {
		t.Errorf("no update from the second room")
	}
	if _, ok := seen[ignored]; ok {
		t.Errorf("the bot heard a chat it was never added to: %+v", seen[ignored])
	}
}

// TestBotHearsCommandsInADirectChat covers the one-person case: no group, no
// invite step, just a DM with the bot. It also pins the rule that a bot only
// hears slash commands -- dispatch checks the prefix before it looks anything up,
// so ordinary text in a DM with a bot is silently not a command.
func TestBotHearsCommandsInADirectChat(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "bot-dm-"+uuid.NewString()[:8]+"@bloom.test", "bot-dm-phone")
	botUserID, botToken := registerBot(t, s, alice.AccessToken, "dm_"+uuid.NewString()[:8])

	// StartDirect is the only membership step a DM needs: the bot lands in
	// conversation_members as the peer, which is what BotMembersInChat reads.
	res := s.request(t, http.MethodPost, "/v1/chats/direct", alice.AccessToken, map[string]any{
		"user_id": botUserID,
	})
	var dm struct {
		ID string `json:"id"`
	}
	decodeJSON(t, res, &dm)
	if dm.ID == "" {
		t.Fatal("direct chat with the bot has no id")
	}

	a := s.dial(t, alice.AccessToken)
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	// Plain text is not a command and must not reach the bot.
	sendText(a, "dm-plain", dm.ID, "hello there")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("ack for the plain message missing")
	}

	sendText(a, "dm-cmd", dm.ID, "/ping")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("ack for the command missing")
	}

	res = s.request(t, http.MethodGet, "/v1/bots/me/updates?timeout=2", botToken, nil)
	var updates botUpdatesResponse
	decodeJSON(t, res, &updates)

	for _, u := range updates.Updates {
		if u.Text == "hello there" {
			t.Errorf("plain text reached the bot as an update: %+v", u)
		}
	}
	var got *botUpdate
	for i := range updates.Updates {
		if updates.Updates[i].Text == "/ping" {
			got = &updates.Updates[i]
		}
	}
	if got == nil {
		t.Fatalf("the DM command never reached the bot: %+v", updates.Updates)
	}
	if got.ConversationID != dm.ID {
		t.Errorf("update conversation %q, want the DM %q", got.ConversationID, dm.ID)
	}
}

// TestBotTokenCannotActAsAnotherBot is the check the /me alias must not weaken:
// me resolves to the token's own bot, and naming a different bot in the path is
// still refused in both directions.
func TestBotTokenCannotActAsAnotherBot(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "bot-two-alice-"+uuid.NewString()[:8]+"@bloom.test", "bot-two-alice-phone")
	firstID, firstToken := registerBot(t, s, alice.AccessToken, "first_"+uuid.NewString()[:8])
	secondID, secondToken := registerBot(t, s, alice.AccessToken, "second_"+uuid.NewString()[:8])

	chatID := newGroup(t, s, alice.AccessToken, "bot-two")
	inviteBot(t, s, alice.AccessToken, chatID, firstID)
	inviteBot(t, s, alice.AccessToken, chatID, secondID)

	body := func() map[string]any {
		return map[string]any{
			"conversation_id":   chatID,
			"client_message_id": uuid.NewString(),
			"content":           map[string]any{"text": map[string]any{"text": "as another bot"}},
		}
	}

	for _, tc := range []struct {
		name  string
		path  string
		token string
	}{
		{"first token, second's id", "/v1/bots/" + secondID + "/messages", firstToken},
		{"second token, first's id", "/v1/bots/" + firstID + "/messages", secondToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := s.request(t, http.MethodPost, tc.path, tc.token, body())
			res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Fatalf("status %d, want 403", res.StatusCode)
			}
		})
	}

	// And the me alias on the poll, which is the same check in the other shape.
	res := s.request(t, http.MethodGet, "/v1/bots/"+secondID+"/updates?timeout=1", firstToken, nil)
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("poll as another bot: status %d, want 403", res.StatusCode)
	}
}
