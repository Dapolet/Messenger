//go:build e2e

package e2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"bloom/server/internal/rpc"
)

const envelopeTimeout = 15 * time.Second

func textContent(text string) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: text}},
	}
}

func sendText(c *wsClient, reqID, chatID string, text string) {
	sendTextID(c, reqID, chatID, uuid.NewString(), text)
}

func sendTextID(c *wsClient, reqID, chatID, clientID, text string) {
	msg := &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: clientID,
		Content:         textContent(text),
	}
	c.send(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_SendMessage{
			SendMessage: msg,
		},
	})
}

// trySendTextID is sendTextID's tolerant twin: it returns the write error
// instead of failing the test. Revocation tests send through a socket the
// server may be closing at that exact instant, where the failure is the point.
func trySendTextID(c *wsClient, reqID, chatID, clientID, text string) error {
	msg := &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: clientID,
		Content:         textContent(text),
	}
	return c.trySend(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_SendMessage{
			SendMessage: msg,
		},
	})
}

func TestFullMessagingJourney(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "alice-"+uuid.NewString()[:8]+"@bloom.test", "alice-phone")
	bob := s.signUp(t, "bob-"+uuid.NewString()[:8]+"@bloom.test", "bob-phone")

	// Alice opens a direct chat with Bob; members only load this thread onto
	// fresh sockets, so connections happen after membership exists.
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)

	// Both sockets receive a Hello identifying themselves.
	aHello := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	bHello := b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	if aHello == nil || bHello == nil {
		t.Fatal("timed out waiting for Hello")
	}
	if aHello.GetHello().GetSelf().GetId() != alice.User.ID || bHello.GetHello().GetSelf().GetId() != bob.User.ID {
		t.Fatalf("hello self mismatch: %s %s", aHello.GetHello().GetSelf().GetId(), bHello.GetHello().GetSelf().GetId())
	}

	// Alice sends the first message. The sender ack is a direct response (no
	// fanout), so asserting it acts as a prime: this first publish is what
	// creates the chat-channel subscription, which always races the very first
	// publish on a fresh channel.
	sendText(a, "r-send-1", chatID, "hello bob")
	ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if ack == nil || ack.GetAck().GetSeq() != 1 || ack.GetAck().GetConversationId() != chatID {
		t.Fatalf("unexpected ack: %+v", ack)
	}

	// Retrying the same client_message_id is idempotent: same ack, no new seq.
	sendTextID(a, "r-send-2", chatID, "4fe4f2b4-4a71-4c4a-9b5e-4e4f5a11a001", "hello bob")
	resend := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if resend == nil || resend.GetAck().GetSeq() != 2 {
		t.Fatalf("second send seq = %d, want 2", resend.GetAck().GetSeq())
	}
	// This second publish post-dates the subscription the first send created,
	// so the fanout echo to Bob is deterministic: assert live peer delivery.
	// Earlier echo frames (e.g. the seq-1 echo) may still be queued, so the
	// predicate targets the specific seq.
	bEcho := b.receive(func(env *rpc.ServerEnvelope) bool {
		msgs := env.GetNewMessages().GetMessages()
		return len(msgs) > 0 && msgs[0].GetSeq() == 2
	}, envelopeTimeout)
	if bEcho == nil {
		t.Fatal("timed out waiting for bob's fanout echo (seq 2)")
	}
	got := bEcho.GetNewMessages().GetMessages()[0]
	if got.GetSenderId() != alice.User.ID || got.GetContent().GetText().GetText() != "hello bob" {
		t.Fatalf("bob received wrong message: %+v", got)
	}
	sendTextID(a, "r-send-2", chatID, "4fe4f2b4-4a71-4c4a-9b5e-4e4f5a11a001", "hello bob")
	dupAck := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if dupAck == nil || dupAck.GetAck().GetSeq() != resend.GetAck().GetSeq() {
		t.Fatalf("duplicate send ack seq %+v, want %d", dupAck.GetAck(), resend.GetAck().GetSeq())
	}

	// Bob replies on the same thread.
	sendText(b, "r-bob-1", chatID, "i'm good")
	bobAck := b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if bobAck.GetAck().GetSeq() != 3 {
		t.Fatalf("bob ack seq = %d, want 3", bobAck.GetAck().GetSeq())
	}
	aReply := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetNewMessages() != nil }, envelopeTimeout)
	if aReply.GetNewMessages().GetMessages()[0].GetSeq() != 3 {
		t.Fatalf("alice received seq %d, want 3", aReply.GetNewMessages().GetMessages()[0].GetSeq())
	}

	// Bob marks everything delivered+read; Alice sees both receipts.
	b.send(&rpc.ClientEnvelope{Msg: &rpc.ClientEnvelope_DeliveredUpTo{DeliveredUpTo: &rpc.DeliveredUpTo{ConversationId: chatID, Seq: 3}}})
	b.send(&rpc.ClientEnvelope{Msg: &rpc.ClientEnvelope_ReadUpTo{ReadUpTo: &rpc.ReadUpTo{ConversationId: chatID, Seq: 3}}})

	delivered := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetDeliveredReceipt() != nil }, envelopeTimeout)
	if delivered.GetDeliveredReceipt().GetUserId() != bob.User.ID || delivered.GetDeliveredReceipt().GetSeq() != 3 {
		t.Fatalf("delivered receipt wrong: %+v", delivered.GetDeliveredReceipt())
	}
	read := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetReadReceipt() != nil }, envelopeTimeout)
	if read.GetReadReceipt().GetUserId() != bob.User.ID || read.GetReadReceipt().GetSeq() != 3 {
		t.Fatalf("read receipt wrong: %+v", read.GetReadReceipt())
	}

	// Typing indicators fan out to the peer.
	b.send(&rpc.ClientEnvelope{Msg: &rpc.ClientEnvelope_Typing{Typing: &rpc.Typing{ConversationId: chatID, UserId: bob.User.ID, IsTyping: true}}})
	typingOn := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetTyping() != nil }, envelopeTimeout)
	if !typingOn.GetTyping().GetIsTyping() || typingOn.GetTyping().GetUserId() != bob.User.ID {
		t.Fatalf("typing-on wrong: %+v", typingOn.GetTyping())
	}
	b.send(&rpc.ClientEnvelope{Msg: &rpc.ClientEnvelope_Typing{Typing: &rpc.Typing{ConversationId: chatID, UserId: bob.User.ID, IsTyping: false}}})
	typingOff := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetTyping() != nil && !env.GetTyping().GetIsTyping() }, envelopeTimeout)
	if typingOff == nil {
		t.Fatal("typing-off not received")
	}

	// Edit and delete for everyone propagate with tombstones and stamps.
	edited := &rpc.EditMessage{ConversationId: chatID, MessageId: ack.GetAck().GetMessageId(), Content: textContent("hello bob!")}
	a.send(&rpc.ClientEnvelope{RequestId: "r-edit", Msg: &rpc.ClientEnvelope_EditMessage{EditMessage: edited}})
	updated := b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetMessageUpdated() != nil }, envelopeTimeout)
	if updated.GetMessageUpdated().GetMessage().GetContent().GetText().GetText() != "hello bob!" ||
		updated.GetMessageUpdated().GetMessage().GetEditedAt() == 0 {
		t.Fatalf("edit not propagated: %+v", updated.GetMessageUpdated())
	}

	deleted := &rpc.DeleteMessage{ConversationId: chatID, MessageId: resend.GetAck().GetMessageId(), ForEveryone: true}
	a.send(&rpc.ClientEnvelope{RequestId: "r-del", Msg: &rpc.ClientEnvelope_DeleteMessage{DeleteMessage: deleted}})
	del := b.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetMessageDeleted() != nil && env.GetMessageDeleted().GetForEveryone()
	}, envelopeTimeout)
	if del.GetMessageDeleted().GetMessageId() != resend.GetAck().GetMessageId() {
		t.Fatalf("delete not propagated for everyone: %+v", del.GetMessageDeleted())
	}

	// Reconnect from scratch syncs the whole conversation via gap + difference.
	b2 := s.dial(t, bob.AccessToken)
	_ = b2.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	b2.send(&rpc.ClientEnvelope{
		Msg: &rpc.ClientEnvelope_SyncQuery{SyncQuery: &rpc.SyncQuery{LastSeqs: map[string]uint64{chatID: 0}}},
	})
	gap := b2.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetSyncGap() != nil && env.GetSyncGap().GetConversationId() == chatID
	}, envelopeTimeout)
	if gap == nil || gap.GetSyncGap().GetAfterSeq() != 0 {
		t.Fatalf("expected sync gap from 0, got %+v", gap)
	}

	res := s.request(t, "GET", "/v1/chats/"+chatID+"/difference?after_seq=0", bob.AccessToken, nil)
	var body struct {
		Messages  []json.RawMessage `json:"messages"`
		Watermark uint64            `json:"watermark"`
	}
	decodeJSON(t, res, &body)
	if body.Watermark != 3 || len(body.Messages) != 3 {
		t.Fatalf("difference = watermark %d, %d messages; want 3/3", body.Watermark, len(body.Messages))
	}
	type diffMsg struct {
		Seq       string `json:"seq"`
		EditedAt  string `json:"editedAt"`
		DeletedAt string `json:"deletedAt"`
	}
	seqs := map[string]diffMsg{}
	for _, raw := range body.Messages {
		var m diffMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("decode message: %v", err)
		}
		seqs[m.Seq] = m
	}
	if m, ok := seqs["1"]; !ok || m.DeletedAt != "" || m.EditedAt == "" {
		t.Fatalf("msg1 should be edited, not deleted: %+v", seqs["1"])
	}
	if m, ok := seqs["2"]; !ok || m.DeletedAt == "" {
		t.Fatalf("msg2 should carry a delete tombstone: %+v", seqs["2"])
	}
	if m, ok := seqs["3"]; !ok || m.DeletedAt != "" {
		t.Fatalf("msg3 should be untouched: %+v", seqs["3"])
	}

	// List shows per-user unread: Bob read everything, Alice has not.
	res = s.request(t, "GET", "/v1/chats", alice.AccessToken, nil)
	var chats []struct {
		ID          string `json:"id"`
		UnreadCount uint64 `json:"unread_count"`
	}
	decodeJSON(t, res, &chats)
	if len(chats) != 1 || chats[0].ID != chatID || chats[0].UnreadCount != 3 {
		t.Fatalf("alice chat list = %+v", chats)
	}

	// Session revoke kills the live socket.
	res = s.request(t, "GET", "/v1/auth/sessions", bob.AccessToken, nil)
	var sessions []struct {
		ID        string `json:"id"`
		IsCurrent bool   `json:"is_current"`
	}
	decodeJSON(t, res, &sessions)
	var bobSession string
	for _, sess := range sessions {
		if sess.IsCurrent {
			bobSession = sess.ID
		}
	}
	if bobSession == "" {
		t.Fatal("no current session listed for bob")
	}
	// Bob logs out from the very session that owns the live sockets.
	res = s.request(t, "POST", "/v1/auth/sessions/"+bobSession+"/revoke", bob.AccessToken, nil)
	decodeJSON(t, res, &struct{}{})
	waitClose(t, b)
	waitClose(t, b2)

	// Unauthenticated websocket connects are rejected.
	u := strings.TrimPrefix(s.srv.URL, "http")
	u = "ws://" + strings.TrimPrefix(u, "://") + "/v1/ws"
	_, _, err := websocket.Dial(ctx, u, nil)
	if err == nil {
		t.Fatal("ws without token accepted")
	}
}

// waitClose asserts the socket reaches EOF within the timeout.
func waitClose(t *testing.T, c *wsClient) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(envelopeTimeout):
		t.Fatalf("socket did not close within %s", envelopeTimeout)
	}
}
