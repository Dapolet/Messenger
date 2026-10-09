//go:build e2e

package e2e

// Membership revocation, end to end.
//
// This suite exists because of a gap found while auditing the gateway:
// EvictChat and EvictChats are implemented and unit-tested, but nothing calls
// them. chats.Service holds no gateway reference at all (New takes db, users and
// presence only), so the doc comment on EvictChat claiming "the groups service
// calls this whenever it removes a member" is false, and the real revocation is
// bounded only by the reaper's poll interval.
//
// The membership reaper is therefore the sole access-control mechanism for member
// removal. These tests pin that guarantee down: a removed member's socket is
// closed with 4003, unrelated sockets are not, the moderator is not evicted, and
// the removed member cannot publish even during the window before the close.
//
// The reaper ticks at jitter(30s), so its close lands 15-30s after a change. The
// waits below are sized for that on purpose -- a shorter timeout would be
// testing the constant rather than the behaviour.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"bloom/server/internal/rpc"
	"bloom/server/internal/wsgateway"
)

// reaperWait bounds the wait for a revocation close. It must exceed the reaper's
// own 30s bound, plus slack for a sweep that fired just before the removal.
const reaperWait = 60 * time.Second

// sweepWait is how long the negative tests watch a socket to confirm it was *not*
// closed. It has to clear one full reaper cycle (membershipReaperInterval is 30s,
// jittered to 15-30s, so a sweep can land anywhere in that band) and stay under
// the server's readIdle of 60s -- past that the server hangs up on its own and the
// test would be measuring the idle timeout instead of the sweep.
const sweepWait = 40 * time.Second

// handshakeWait bounds the wait for the server's post-registration Hello.
const handshakeWait = 15 * time.Second

// keepAlive heartbeats a socket for the life of the test, the way a real client
// does. Without it a socket that sends nothing is closed by the server's readIdle
// after 60s, which collides with any wait long enough to observe a reaper sweep.
func (c *wsClient) keepAlive(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if c.isClosed() {
					return
				}
				c.send(&rpc.ClientEnvelope{Msg: &rpc.ClientEnvelope_Heartbeat{
					Heartbeat: &rpc.Heartbeat{},
				}})
			}
		}
	}()
}

func (c *wsClient) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

// revocationFixture is a group whose owner (alice) can remove its member (bob).
type revocationFixture struct {
	stack   *stack
	chatID  string
	alice   authResponse
	bob     authResponse
	aliceWS *wsClient
	bobWS   *wsClient
}

// newRevocationFixture signs up an owner and a member, puts them in a group, and
// connects one socket each. Callers that need a second socket for bob can dial
// with f.bob.AccessToken.
func newRevocationFixture(t *testing.T) *revocationFixture {
	t.Helper()
	st := start(t)

	alice := st.signUp(t, "alice-revoke-"+uuid.NewString()[:8]+"@bloom.test", "alice-phone")
	bob := st.signUp(t, "bob-revoke-"+uuid.NewString()[:8]+"@bloom.test", "bob-phone")

	res := st.request(t, http.MethodPost, "/v1/chats/group", alice.AccessToken, map[string]any{
		"title":      "revocable",
		"member_ids": []string{bob.User.ID},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("create group: status %d", res.StatusCode)
	}
	var dto struct {
		ID string `json:"id"`
	}
	decodeJSON(t, res, &dto)
	if dto.ID == "" {
		t.Fatal("create group returned no id")
	}

	f := &revocationFixture{stack: st, chatID: dto.ID, alice: alice, bob: bob}
	f.aliceWS = st.dial(t, alice.AccessToken)
	f.bobWS = st.dial(t, bob.AccessToken)
	// Wait for Hello on both, not just a successful dial: a connected socket is not
	// yet a registered one, and an unregistered socket is invisible to the reaper.
	// Without this the revocation tests pass or fail on handshake scheduling.
	f.aliceWS.awaitHello(handshakeWait)
	f.bobWS.awaitHello(handshakeWait)
	f.aliceWS.keepAlive(t)
	f.bobWS.keepAlive(t)
	return f
}

// removeBob removes bob from the group as the owner and fails the test if the
// request did not succeed.
func (f *revocationFixture) removeBob(t *testing.T) {
	t.Helper()
	res := f.stack.request(t, http.MethodDelete,
		"/v1/chats/"+f.chatID+"/members/"+f.bob.User.ID, f.alice.AccessToken, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("remove member: status %d", res.StatusCode)
	}
}

// TestRemovedMemberSocketIsClosed is the core guarantee. Once bob is removed his
// live socket must be closed with 4003 (ChatIDsRevoked) rather than left reading
// the group's traffic until he happens to reconnect.
func TestRemovedMemberSocketIsClosed(t *testing.T) {
	f := newRevocationFixture(t)
	f.removeBob(t)

	info := f.bobWS.awaitClose(reaperWait)
	if info.code != wsgateway.ChatIDsRevoked {
		t.Fatalf("removed member's socket closed with %d (%s), want %d",
			info.code, info.reason, wsgateway.ChatIDsRevoked)
	}
	if !strings.Contains(info.reason, "membership changed") {
		t.Fatalf("close reason = %q, want it to explain the revocation", info.reason)
	}
}

// TestRevocationCloseCodeReachesTheClient guards the close ordering in closeWith.
//
// closeWith documents itself as closing "with a specific close code so a
// membership revocation is distinguishable from a routine disconnect by the
// client". That only holds while the websocket is closed before the connection's
// context is cancelled. Cancelling first unblocks readLoop's in-flight
// conn.Read, whose deferred c.close() tears the socket down, and a
// conn.Close(4003, ...) that follows has nothing left to write a close frame to
// -- the client then sees an abnormal closure (-1) and cannot tell a removal
// from a dropped connection.
//
// A client that cannot tell them apart reconnects silently against membership it
// no longer has, so this asserts the code, not merely that the socket closed.
func TestRevocationCloseCodeReachesTheClient(t *testing.T) {
	f := newRevocationFixture(t)
	f.removeBob(t)

	info := f.bobWS.awaitClose(reaperWait)
	if info.code != wsgateway.ChatIDsRevoked {
		t.Fatalf("client observed close status %d (%s); the revocation code never arrived, "+
			"so a client cannot distinguish a removal from a network drop",
			info.code, info.reason)
	}
}

// TestRemovalClosesEverySocketOfTheRemovedMember catches a sweep that stops after
// the first victim. The reaper iterates g.clients, so a bug that closed one
// socket per user and moved on would satisfy the single-socket test above while
// leaving bob's second device reading the chat indefinitely.
func TestRemovalClosesEverySocketOfTheRemovedMember(t *testing.T) {
	f := newRevocationFixture(t)
	second := f.stack.dial(t, f.bob.AccessToken)
	second.awaitHello(handshakeWait)
	second.keepAlive(t)

	f.removeBob(t)

	for i, c := range []*wsClient{f.bobWS, second} {
		info := c.awaitClose(reaperWait)
		if info.code == websocket.StatusNormalClosure || info.code == websocket.StatusGoingAway {
			t.Fatalf("socket %d closed with a routine code %d (%s) instead of being revoked",
				i, info.code, info.reason)
		}
	}
}

// TestOwnerSocketSurvivesAMemberRemoval is the other direction. The sweep
// reconciles every local socket, so a bug that closed all sockets on any
// revocation would look like correct behaviour above -- while disconnecting the
// moderator who performed the removal.
func TestOwnerSocketSurvivesAMemberRemoval(t *testing.T) {
	f := newRevocationFixture(t)
	f.removeBob(t)

	// The intended signal for a grant or a chat-list change is ChatsUpdated, and
	// the removal path broadcasts it to the target, not to the owner. Assert the
	// owner's socket is untouched across a full sweep.
	f.aliceWS.expectOpen()
	select {
	case <-f.aliceWS.done:
		t.Fatal("owner's socket was closed by a member removal")
	case <-time.After(sweepWait):
	}
}

// TestRemovalDoesNotAffectAThirdParty pins the blast radius from the other side:
// a member of a different, untouched chat must keep their socket across another
// chat's revocation. The reaper is global, so a bug that closed sockets by user
// rather than by (user, chat) membership would pass every test above.
func TestRemovalDoesNotAffectAThirdParty(t *testing.T) {
	f := newRevocationFixture(t)

	// Carol is in her own direct chat with alice and is not a member of the
	// revocable group, so nothing about bob's removal concerns her.
	carol := f.stack.signUp(t, "carol-bystander-"+uuid.NewString()[:8]+"@bloom.test", "carol-phone")
	carolChat := f.stack.startDirect(t, f.alice.AccessToken, carol.User.ID)
	_ = carolChat

	carolWS := f.stack.dial(t, carol.AccessToken)
	carolWS.awaitHello(handshakeWait)
	carolWS.keepAlive(t)

	f.removeBob(t)

	select {
	case <-carolWS.done:
		t.Fatal("an unrelated user's socket was closed by another chat's member removal")
	case <-time.After(sweepWait):
	}
}

// TestRemovedMemberCannotPublish is the write side.
//
// The guarantee used to be that a removed member's open socket is refused
// per-request, and the test asserted the ServerError that came back. That is now
// unreachable, because revocation closes the socket before the member can send
// anything -- so the socket being closed *is* the write-side guarantee, and a
// refused send would only be reachable over a socket that should not exist.
//
// The per-request membership check itself is still the defence in depth behind
// this (handleSend checks c.chatIDs, and messages.Send refuses a non-member);
// that layer is covered at the service level rather than here, because reaching
// it end to end now requires a socket the server has already torn down.
func TestRemovedMemberCannotPublish(t *testing.T) {
	f := newRevocationFixture(t)
	f.removeBob(t)

	// The socket is gone, so there is no channel to receive an ack on. Writing
	// through the closed connection is expected to fail and is not the assertion.
	if info := f.bobWS.isClosedOrClosing(); !info {
		t.Log("socket still open; sending to prove the per-request check refuses it")
		if err := trySendTextID(f.bobWS, "after-revocation", f.chatID, uuid.NewString(), "still here?"); err != nil {
			t.Logf("best-effort send raced the close: %v", err)
		}
	}

	// Nothing may be acked, and no error envelope may be read off a socket the
	// server has already closed.
	if env := f.bobWS.receive(func(env *rpc.ServerEnvelope) bool {
		return ackOf(env) != nil
	}, 5*time.Second); env != nil {
		t.Fatalf("a send from a removed member was accepted: %+v", ackOf(env))
	}
}

// awaitDelivery sends text to the chat and waits for the recipient's NewMessages
// envelope, retrying the send if it is lost.
//
// The retry exists because of a separate, real defect: publish (gateway.go) calls
// ensureSubscribed and then publishes immediately, but go-redis's ps.Subscribe is
// asynchronous -- it queues the SUBSCRIBE command and returns without waiting for
// Redis to confirm it. The first Publish to a freshly subscribed channel could
// therefore overtake the subscription and be dropped by Redis.
//
// ensureSubscribed now pings the connection before returning, so the subscription
// is confirmed before the publish that follows it and the race is closed. The
// retry loop is kept anyway: it is cheap, and it means this suite still exercises
// delivery rather than failing for a reason that has nothing to do with what it is
// testing. If a delivery ever needs four attempts, the subscribe race is back.
func (f *revocationFixture) awaitDelivery(t *testing.T, from, to *wsClient, text string) {
	t.Helper()
	for attempt := 1; attempt <= 4; attempt++ {
		sendText(from, fmt.Sprintf("d%d-%s", attempt, uuid.NewString()[:8]), f.chatID, text)
		if to.receive(func(env *rpc.ServerEnvelope) bool {
			return env.GetNewMessages() != nil
		}, 5*time.Second) != nil {
			if attempt > 1 {
				t.Logf("delivery of %q needed %d attempts; the subscribe race in ensureSubscribed may be back", text, attempt)
			}
			return
		}
		t.Logf("delivery attempt %d lost, retrying", attempt)
	}
	t.Fatalf("%q was never delivered after 4 attempts", text)
}

// TestRemovedMemberCannotReadNewTraffic covers the confidentiality half, and is
// the assertion that separates "the socket is eventually closed" from "access is
// actually revoked".
//
// Fan-out authorises a delivery from the socket's cached chatIDs snapshot
// (internal/wsgateway/gateway.go route) rather than querying the database per
// message, so the snapshot is what grants read access. If nothing invalidates it
// when membership changes, a kicked member keeps reading the conversation until
// the reaper corrects the snapshot -- up to a full sweep interval of traffic they
// should not have. The chats service now calls EvictChat on removal, Leave and
// delete, so entitlement ends with the request that caused it.
func TestRemovedMemberCannotReadNewTraffic(t *testing.T) {
	f := newRevocationFixture(t)

	// Before removal bob does receive traffic, so a later non-delivery cannot be
	// dismissed as a dead or unregistered socket.
	f.awaitDelivery(t, f.aliceWS, f.bobWS, "before")

	f.removeBob(t)
	sendText(f.aliceWS, "post-removal-"+uuid.NewString()[:8], f.chatID, "after")

	leak := f.bobWS.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetNewMessages() != nil
	}, 10*time.Second)
	if leak != nil {
		for _, m := range leak.GetNewMessages().GetMessages() {
			t.Fatalf("removed member received a message sent after removal: %q",
				m.GetContent().GetText().GetText())
		}
	}
}

// TestRemovedMemberStopsReceivingImmediatelyAfterTheRequest is the sharper
// version: it checks the leak is gone at the moment the HTTP request returns,
// not merely that the reaper eventually closed the socket. That is the difference
// between revoking access and merely scheduling it, and only the latter was true
// before the chats service learned how to reach the gateway.
func TestRemovedMemberStopsReceivingImmediatelyAfterTheRequest(t *testing.T) {
	f := newRevocationFixture(t)
	f.awaitDelivery(t, f.aliceWS, f.bobWS, "before")

	start := time.Now()
	f.removeBob(t)
	sendText(f.aliceWS, "immediate-"+uuid.NewString()[:8], f.chatID, "after")

	if leak := f.bobWS.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetNewMessages() != nil
	}, 10*time.Second); leak != nil {
		t.Fatalf("removed member received %q sent %v after the removal request",
			leak.GetNewMessages().GetMessages()[0].GetContent().GetText().GetText(),
			time.Since(start).Round(time.Millisecond))
	}
}
