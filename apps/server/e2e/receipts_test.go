//go:build e2e

package e2e

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
)

// sendTextSeq queues a plain text message and returns its assigned seq.
func sendTextSeq(c *wsClient, reqID, chatID, text string) uint64 {
	sendText(c, reqID, chatID, text)
	ack := c.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if ack == nil {
		return 0
	}
	return ack.GetAck().GetSeq()
}

type messagesResponse struct {
	// seq itself is a protojson string, which this test does not assert on.
	Messages         []struct{ ID string } `json:"messages"`
	Watermark        uint64                `json:"watermark"`
	PeerDeliveredSeq uint64                `json:"peer_delivered_seq"`
	PeerReadSeq      uint64                `json:"peer_read_seq"`
}

// The paginated-open response carries the peer's watermarks so the client can
// seed its sent/delivered/read ticks. Without them every historical message
// reverts to "sent" on every reopen.
func TestChatMessagesCarriesPeerReceiptWatermarks(t *testing.T) {
	s := start(t)
	alice := s.signUp(t, "wm-alice-"+uuid.NewString()[:8]+"@bloom.test", "wm-alice")
	bob := s.signUp(t, "wm-bob-"+uuid.NewString()[:8]+"@bloom.test", "wm-bob")
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)

	// A fresh direct chat can already carry system messages, so track the last
	// seq rather than assuming the thread starts at 1.
	var last uint64
	for i, reqID := range []string{"wm-1", "wm-2", "wm-3"} {
		seq := sendTextSeq(a, reqID, chatID, "hello")
		if i > 0 && seq != last+1 {
			t.Fatalf("message %d seq = %d, want %d (seqs must be contiguous)", i, seq, last+1)
		}
		last = seq
	}

	// Nothing read yet: the fields must be present and zero, not missing.
	var page messagesResponse
	res := s.request(t, "GET", "/v1/chats/"+chatID+"/messages?limit=50", alice.AccessToken, nil)
	decodeJSON(t, res, &page)
	if len(page.Messages) != int(last) || page.Watermark != last {
		t.Fatalf("page has %d messages and watermark %d, want %d of each", len(page.Messages), page.Watermark, last)
	}
	if page.PeerDeliveredSeq != 0 || page.PeerReadSeq != 0 {
		t.Fatalf("fresh chat peer watermarks = (%d, %d), want (0, 0)", page.PeerDeliveredSeq, page.PeerReadSeq)
	}

	// Bob marks all three delivered but only the first two read. The two fields
	// must stay distinct, otherwise "delivered" and "read" collapse into one
	// tick and the UI lies about what the peer has actually seen.
	b.send(&rpc.ClientEnvelope{RequestId: "wm-delivered", Msg: &rpc.ClientEnvelope_DeliveredUpTo{
		DeliveredUpTo: &rpc.DeliveredUpTo{ConversationId: chatID, Seq: last},
	}})
	b.send(&rpc.ClientEnvelope{RequestId: "wm-read", Msg: &rpc.ClientEnvelope_ReadUpTo{
		ReadUpTo: &rpc.ReadUpTo{ConversationId: chatID, Seq: last - 1},
	}})
	gotDelivered := b.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetDeliveredReceipt() != nil
	}, envelopeTimeout)
	if gotDelivered == nil {
		t.Fatal("timed out waiting for bob's delivered receipt")
	}
	gotRead := b.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetReadReceipt() != nil
	}, envelopeTimeout)
	if gotRead == nil {
		t.Fatal("timed out waiting for bob's read receipt")
	}

	page = messagesResponse{}
	res = s.request(t, "GET", "/v1/chats/"+chatID+"/messages?limit=50", alice.AccessToken, nil)
	decodeJSON(t, res, &page)
	if page.PeerDeliveredSeq != last || page.PeerReadSeq != last-1 {
		t.Fatalf("peer watermarks = (%d, %d), want (%d, %d)",
			page.PeerDeliveredSeq, page.PeerReadSeq, last, last-1)
	}

	// The observer's own state is not folded in: alice has read nothing, so
	// bob's view of the chat reports the same numbers, not alice's.
	page = messagesResponse{}
	res = s.request(t, "GET", "/v1/chats/"+chatID+"/messages?limit=50", bob.AccessToken, nil)
	decodeJSON(t, res, &page)
	if page.PeerDeliveredSeq != 0 || page.PeerReadSeq != 0 {
		t.Fatalf("bob's peer watermarks = (%d, %d), want (0, 0)", page.PeerDeliveredSeq, page.PeerReadSeq)
	}
}

// The difference and search pages hydrate into an already-open conversation and
// deliberately omit the peer watermarks, so a client that trusts them there
// cannot rewind ticks it already has.
func TestChatDifferenceOmitsPeerWatermarks(t *testing.T) {
	s := start(t)
	alice := s.signUp(t, "diff-alice-"+uuid.NewString()[:8]+"@bloom.test", "diff-alice")
	bob := s.signUp(t, "diff-bob-"+uuid.NewString()[:8]+"@bloom.test", "diff-bob")
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	sendTextSeq(a, "diff-1", chatID, "one")
	last := sendTextSeq(a, "diff-2", chatID, "two")

	b.send(&rpc.ClientEnvelope{RequestId: "diff-read", Msg: &rpc.ClientEnvelope_ReadUpTo{
		ReadUpTo: &rpc.ReadUpTo{ConversationId: chatID, Seq: last},
	}})
	if b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetReadReceipt() != nil }, envelopeTimeout) == nil {
		t.Fatal("timed out waiting for bob's read receipt")
	}

	var page map[string]json.RawMessage
	res := s.request(t, "GET", "/v1/chats/"+chatID+"/difference?after_seq=0", alice.AccessToken, nil)
	decodeJSON(t, res, &page)
	if _, ok := page["peer_read_seq"]; ok {
		t.Fatalf("difference response unexpectedly carries peer watermarks: %s", page["peer_read_seq"])
	}
}
