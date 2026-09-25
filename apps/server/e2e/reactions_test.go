//go:build e2e

package e2e

import (
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/rpc"
)

// react sends a ReactMessage and returns nothing (frames are asserted later).
func react(c *wsClient, reqID, chatID, messageID, emoji string, remove bool) {
	c.send(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_ReactMessage{ReactMessage: &rpc.ReactMessage{
			ConversationId: chatID,
			MessageId:      messageID,
			Emoji:          emoji,
			Remove:         remove,
		}},
	})
}

// reactSummary asserts a received MessageReacted for messageID carries exactly
// the given emoji->count map with mine cleared on every row (broadcasts are
// per-count only; each client knows its own reactions).
func reactSummary(t *testing.T, c *wsClient, messageID string, want map[string]uint32) *rpc.MessageReacted {
	t.Helper()
	ev := c.receive(func(env *rpc.ServerEnvelope) bool {
		mr := env.GetMessageReacted()
		return mr != nil && mr.GetMessageId() == messageID
	}, envelopeTimeout)
	if ev == nil {
		t.Fatalf("timed out waiting for MessageReacted id=%s", messageID)
	}
	got := map[string]uint32{}
	for _, r := range ev.GetMessageReacted().GetReactions() {
		got[r.GetEmoji()] = r.GetCount()
	}
	for emoji, count := range want {
		if got[emoji] != count {
			t.Fatalf("reaction summary id=%s: %+v, want %s=%d", messageID, got, emoji, count)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("reaction summary id=%s: %+v, want %+v", messageID, got, want)
	}
	for _, r := range ev.GetMessageReacted().GetReactions() {
		if r.GetMine() {
			t.Fatalf("broadcast reaction carries mine: %+v", r)
		}
	}
	return ev.GetMessageReacted()
}

func TestReactionJourney(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "reac-alice-"+uuid.NewString()[:8]+"@morse.test", "reac-alice-phone")
	bob := s.signUp(t, "reac-bob-"+uuid.NewString()[:8]+"@morse.test", "reac-bob-phone")
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	_ = b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	// Prime the socket/channel and get a message id to react to.
	sendText(a, "reac-send-1", chatID, "react me")
	ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	msgID := ack.GetAck().GetMessageId()

	// Alice reacts; the first live publish races subscription, so both sockets
	// are left warm by the send above. Alice's broadcast: count 1, no mine.
	react(a, "reac-1", chatID, msgID, "👍", false)
	gotA := reactSummary(t, a, msgID, map[string]uint32{"👍": 1})
	gotB := reactSummary(t, b, msgID, map[string]uint32{"👍": 1})
	if gotA.GetConversationId() != chatID || gotB.GetConversationId() != chatID {
		t.Fatalf("reaction conversation mismatch: %s %s", gotA.GetConversationId(), gotB.GetConversationId())
	}

	// Bob adds the same reaction: count 2 on both sockets.
	react(b, "reac-2", chatID, msgID, "👍", false)
	reactSummary(t, a, msgID, map[string]uint32{"👍": 2})
	reactSummary(t, b, msgID, map[string]uint32{"👍": 2})

	// Bob switches to a heart: replaces his thumbs-up.
	react(b, "reac-3", chatID, msgID, "❤️", false)
	reactSummary(t, a, msgID, map[string]uint32{"👍": 1, "❤️": 1})
	reactSummary(t, b, msgID, map[string]uint32{"👍": 1, "❤️": 1})

	// Bob removes his heart.
	react(b, "reac-4", chatID, msgID, "❤️", true)
	reactSummary(t, a, msgID, map[string]uint32{"👍": 1})
	reactSummary(t, b, msgID, map[string]uint32{"👍": 1})

	// REST difference hydrates mine per-observer for the requesting user.
	res := s.request(t, "GET", "/v1/chats/"+chatID+"/difference?after_seq=0", alice.AccessToken, nil)
	var body struct {
		Messages []struct {
			ID        string `json:"id"`
			Reactions []struct {
				Emoji string `json:"emoji"`
				Count uint32 `json:"count"`
				Mine  bool   `json:"mine"`
			} `json:"reactions"`
		} `json:"messages"`
	}
	decodeJSON(t, res, &body)
	var mineAlice *struct {
		Emoji string `json:"emoji"`
		Count uint32 `json:"count"`
		Mine  bool   `json:"mine"`
	}
	for _, m := range body.Messages {
		if m.ID != msgID {
			continue
		}
		for _, r := range m.Reactions {
			if r.Emoji == "👍" {
				r := r
				mineAlice = &r
			}
		}
	}
	if mineAlice == nil || mineAlice.Count != 1 || !mineAlice.Mine {
		t.Fatalf("alice per-observer mine wrong: %+v (want count 1, mine true)", mineAlice)
	}

	res = s.request(t, "GET", "/v1/chats/"+chatID+"/difference?after_seq=0", bob.AccessToken, nil)
	var bobBody struct {
		Messages []struct {
			ID        string `json:"id"`
			Reactions []struct {
				Emoji string `json:"emoji"`
				Count uint32 `json:"count"`
				Mine  bool   `json:"mine"`
			} `json:"reactions"`
		} `json:"messages"`
	}
	decodeJSON(t, res, &bobBody)
	var mineBob *struct {
		Emoji string `json:"emoji"`
		Count uint32 `json:"count"`
		Mine  bool   `json:"mine"`
	}
	for _, m := range bobBody.Messages {
		if m.ID != msgID {
			continue
		}
		for _, r := range m.Reactions {
			if r.Emoji == "👍" {
				r := r
				mineBob = &r
			}
		}
	}
	if mineBob == nil || mineBob.Count != 1 || mineBob.Mine {
		t.Fatalf("bob per-observer mine wrong: %+v (want count 1, mine false)", mineBob)
	}

	// A non-member cannot react: forbidden error on the wire.
	charlie := s.signUp(t, "reac-char-"+uuid.NewString()[:8]+"@morse.test", "reac-char-phone")
	ch := s.dial(t, charlie.AccessToken)
	_ = ch.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	react(ch, "reac-nope", chatID, msgID, "👀", false)
	errEv := ch.receive(func(env *rpc.ServerEnvelope) bool { return env.GetError() != nil }, envelopeTimeout)
	if errEv == nil || errEv.GetError().GetCode() != rpc.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Fatalf("non-member react error = %+v, want forbidden", errEv)
	}
}
