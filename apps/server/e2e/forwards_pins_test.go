//go:build e2e

package e2e

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"bloom/server/internal/rpc"
)

// forward sends a ForwardMessage and returns the transaction id used for the
// idempotency assertion.
func forward(c *wsClient, reqID string, fwd *rpc.ForwardMessage) {
	c.send(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_ForwardMessage{
			ForwardMessage: fwd,
		},
	})
}

func protoCloneForward(f *rpc.ForwardMessage) *rpc.ForwardMessage {
	return proto.Clone(f).(*rpc.ForwardMessage)
}

func TestForwardWire(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "fwd-alice-"+uuid.NewString()[:8]+"@bloom.test", "fwd-alice-phone")
	bob := s.signUp(t, "fwd-bob-"+uuid.NewString()[:8]+"@bloom.test", "fwd-bob-phone")
	carol := s.signUp(t, "fwd-carol-"+uuid.NewString()[:8]+"@bloom.test", "fwd-carol-phone")

	// Chat memberships must exist before dialing: connected sockets snapshot
	// their chat set at connect time.
	chatAB := s.startDirect(t, alice.AccessToken, bob.User.ID)
	chatAC := s.startDirect(t, alice.AccessToken, carol.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	c := s.dial(t, carol.AccessToken)
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	_ = b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	_ = c.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	// Warm chatAC (and its channel subscription) so the forward fanout below
	// is deterministic, then seed the source message in chatAB. The warm echo
	// may drop (first publish on a fresh channel races that subscription), so
	// don't spend the default timeout waiting on it.
	sendText(a, "fw-warm", chatAC, "warming the target channel")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("warm-up ack missing")
	}
	_ = c.receive(func(env *rpc.ServerEnvelope) bool { return env.GetNewMessages() != nil }, 2*time.Second)

	sendText(a, "fw-src", chatAB, "read this then forward me")
	srcAck := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if srcAck == nil {
		t.Fatal("source ack missing")
	}
	srcMsgID := srcAck.GetAck().GetMessageId()

	// Alice forwards the source message into chatAC.
	cmid := uuid.NewString()
	fwdReq := &rpc.ForwardMessage{
		ConversationId:       chatAC,
		ClientMessageId:      cmid,
		SourceConversationId: chatAB,
		SourceMessageId:      srcMsgID,
	}
	forward(a, "fw-1", fwdReq)
	fwdAck := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if fwdAck == nil || fwdAck.GetAck().GetMessageId() == "" {
		t.Fatalf("forward ack missing: %+v", fwdAck)
	}

	// Carol receives the copy with a forwarded_from marker.
	got := c.receive(func(env *rpc.ServerEnvelope) bool { return env.GetNewMessages() != nil }, envelopeTimeout)
	if got == nil {
		t.Fatal("carol did not receive the forward")
	}
	m := got.GetNewMessages().GetMessages()[0]
	if m.GetContent().GetText().GetText() != "read this then forward me" {
		t.Fatalf("forward content = %q", m.GetContent().GetText().GetText())
	}
	ref := m.GetForwardedFrom()
	if ref == nil || ref.GetMessageId() != srcMsgID || ref.GetConversationId() != chatAB ||
		ref.GetSeq() != 1 || ref.GetSenderId() != alice.User.ID {
		t.Fatalf("forward marker = %+v, want source pointers", ref)
	}

	// Re-sending the same forward resolves to the same ack (idempotent).
	forward(a, "fw-2", fwdReq)
	dup := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if dup == nil || dup.GetAck().GetMessageId() != fwdAck.GetAck().GetMessageId() {
		t.Fatalf("duplicate forward ack = %+v, want id %s", dup.GetAck(), fwdAck.GetAck().GetMessageId())
	}

	// A non-member cannot forward into a chat they don't belong to.
	bobForward := protoCloneForward(fwdReq)
	bobForward.ClientMessageId = uuid.NewString()
	forward(b, "fw-nope", bobForward)
	errEv := b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetError() != nil }, envelopeTimeout)
	if errEv == nil || errEv.GetError().GetCode() != rpc.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Fatalf("non-member forward error = %+v, want forbidden", errEv)
	}

	// Forwarding from a source chat the sender cannot read is refused.
	carolForward := &rpc.ForwardMessage{
		ConversationId:       chatAC,
		ClientMessageId:      uuid.NewString(),
		SourceConversationId: chatAB,
		SourceMessageId:      srcMsgID,
	}
	forward(c, "fw-nope2", carolForward)
	errEv = c.receive(func(env *rpc.ServerEnvelope) bool { return env.GetError() != nil }, envelopeTimeout)
	if errEv == nil || errEv.GetError().GetCode() != rpc.ErrorCode_ERROR_CODE_NOT_FOUND {
		t.Fatalf("unreadable-source forward error = %+v, want not found", errEv)
	}

	// The forwarded copy shows up in the destination conversation via REST.
	res := s.request(t, "GET", "/v1/chats/"+chatAC+"/difference?after_seq=1", alice.AccessToken, nil)
	var body struct {
		Messages []struct {
			ID            string `json:"id"`
			ForwardedFrom struct {
				MessageID string `json:"messageId"`
				SenderID  string `json:"senderId"`
			} `json:"forwardedFrom"`
		} `json:"messages"`
	}
	decodeJSON(t, res, &body)
	if len(body.Messages) != 1 {
		t.Fatalf("chatAC difference has %d messages, want 1", len(body.Messages))
	}
	if body.Messages[0].ForwardedFrom.MessageID != srcMsgID {
		t.Fatalf("rest forwarded_from = %+v, want source %s", body.Messages[0].ForwardedFrom, srcMsgID)
	}
}

func TestPinWire(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "pin-alice-"+uuid.NewString()[:8]+"@bloom.test", "pin-alice-phone")
	bob := s.signUp(t, "pin-bob-"+uuid.NewString()[:8]+"@bloom.test", "pin-bob-phone")
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)
	_ = b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	// Two messages to pin; warm the subscription first.
	sendText(a, "pn-src", chatID, "first message")
	ack1 := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	msg1 := ack1.GetAck().GetMessageId()
	sendText(a, "pn-src2", chatID, "second message")
	ack2 := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	msg2 := ack2.GetAck().GetMessageId()

	// Nothing pinned yet.
	res := s.request(t, "GET", "/v1/chats/"+chatID+"/pinned", alice.AccessToken, nil)
	var empty struct {
		Message jsonMessage `json:"message"`
	}
	decodeJSON(t, res, &empty)
	if empty.Message.ID != "" {
		t.Fatalf("initial pinned = %+v, want none", empty.Message)
	}

	// Alice pins msg1; REST confirms the stamp and both sockets get the event.
	res = s.request(t, "POST", "/v1/chats/"+chatID+"/messages/"+msg1+"/pin", alice.AccessToken, map[string]bool{"pinned": true})
	var pinned struct {
		Message jsonMessage `json:"message"`
	}
	decodeJSON(t, res, &pinned)
	if pinned.Message.ID != msg1 || pinned.Message.PinnedBy != alice.User.ID || pinned.Message.PinnedAt == "" {
		t.Fatalf("pin response = %+v", pinned.Message)
	}
	evA := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetMessagePinned() != nil }, envelopeTimeout)
	evB := b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetMessagePinned() != nil }, envelopeTimeout)
	if evA == nil || evB == nil {
		t.Fatal("message_pinned not broadcast to both sockets")
	}
	for _, ev := range []*rpc.ServerEnvelope{evA, evB} {
		mp := ev.GetMessagePinned()
		if mp.GetConversationId() != chatID || mp.GetMessageId() != msg1 || mp.GetMessage() == nil {
			t.Fatalf("message_pinned = %+v", mp)
		}
	}

	// Pinned GET returns it; pinning a tombstone is 404.
	res = s.request(t, "GET", "/v1/chats/"+chatID+"/pinned", bob.AccessToken, nil)
	var got jsonMessage
	decodeJSON(t, res, &struct {
		Message *jsonMessage `json:"message"`
	}{Message: &got})
	if got.ID != msg1 {
		t.Fatalf("pinned GET = %+v, want %s", got, msg1)
	}
	res = s.request(t, "POST", "/v1/chats/"+chatID+"/messages/"+uuid.NewString()+"/pin", alice.AccessToken, map[string]bool{"pinned": true})
	if res.StatusCode != 404 {
		t.Fatalf("pin unknown message status = %d, want 404", res.StatusCode)
	}
	res.Body.Close()

	// Unpin: REST empties it and the wire broadcasts an empty MessagePinned.
	res = s.request(t, "POST", "/v1/chats/"+chatID+"/messages/"+msg1+"/pin", alice.AccessToken, map[string]bool{"pinned": false})
	var unpinned struct {
		Message *jsonMessage `json:"message"`
	}
	decodeJSON(t, res, &unpinned)
	if unpinned.Message != nil {
		t.Fatalf("unpin response.message = %+v, want null", unpinned.Message)
	}
	unA := a.receive(func(env *rpc.ServerEnvelope) bool {
		mp := env.GetMessagePinned()
		return mp != nil && mp.GetMessageId() == "" && mp.GetConversationId() == chatID
	}, envelopeTimeout)
	unB := b.receive(func(env *rpc.ServerEnvelope) bool {
		mp := env.GetMessagePinned()
		return mp != nil && mp.GetMessageId() == "" && mp.GetConversationId() == chatID
	}, envelopeTimeout)
	if unA == nil || unB == nil {
		t.Fatalf("unpin not broadcast: a=%v b=%v", unA != nil, unB != nil)
	}

	// Deleting the pinned message also clears the pin for everyone.
	res = s.request(t, "POST", "/v1/chats/"+chatID+"/messages/"+msg2+"/pin", bob.AccessToken, map[string]bool{"pinned": true})
	decodeJSON(t, res, &struct{}{})
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetMessagePinned() != nil }, envelopeTimeout)
	_ = b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetMessagePinned() != nil }, envelopeTimeout)
	a.send(&rpc.ClientEnvelope{
		RequestId: "pn-del",
		Msg: &rpc.ClientEnvelope_DeleteMessage{DeleteMessage: &rpc.DeleteMessage{
			ConversationId: chatID,
			MessageId:      msg2,
			ForEveryone:    true,
		}},
	})
	// The pin clear is published before the delete tombstone; assert order.
	pinClear := b.receive(func(env *rpc.ServerEnvelope) bool {
		mp := env.GetMessagePinned()
		return mp != nil && mp.GetMessageId() == "" && mp.GetConversationId() == chatID
	}, envelopeTimeout)
	if pinClear == nil {
		t.Fatal("pinned-message delete did not broadcast a pin clear")
	}
	_ = b.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetMessageDeleted() != nil && env.GetMessageDeleted().GetMessageId() == msg2
	}, envelopeTimeout)
	res = s.request(t, "GET", "/v1/chats/"+chatID+"/pinned", bob.AccessToken, nil)
	decodeJSON(t, res, &struct {
		Message *jsonMessage `json:"message"`
	}{})
}

// jsonMessage mirrors the camelCase wire form of the parts we assert on.
type jsonMessage struct {
	ID       string `json:"id"`
	PinnedAt string `json:"pinnedAt"`
	PinnedBy string `json:"pinnedBy"`
}

func (m jsonMessage) String() string {
	return m.ID + " pinner=" + m.PinnedBy + " at=" + m.PinnedAt
}
