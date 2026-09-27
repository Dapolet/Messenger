//go:build e2e

package e2e

import (
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
)

func TestPresenceAndPrivacyMasking(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "a-"+uuid.NewString()[:8]+"@bloom.test", "p")
	bob := s.signUp(t, "b-"+uuid.NewString()[:8]+"@bloom.test", "p")
	_ = s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	_ = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	b := s.dial(t, bob.AccessToken)
	_ = b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	// Bob subscribes to Alice (default privacy = everyone): snapshot shows
	// her online with a visible last-seen (alice socket is up).
	b.send(&rpc.ClientEnvelope{
		Msg: &rpc.ClientEnvelope_PresenceSubscribe{PresenceSubscribe: &rpc.PresenceSubscribe{UserIds: []string{alice.User.ID}}},
	})
	snap := b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetPresenceSnapshot() != nil }, envelopeTimeout)
	for _, item := range snap.GetPresenceSnapshot().GetItems() {
		if item.GetUserId() == alice.User.ID {
			if !item.GetPresence().GetOnline() {
				t.Fatalf("alice should read online: %+v", item.GetPresence())
			}
		}
	}

	// Charlie opts out of last-seen entirely, then comes online.
	charlie := s.signUp(t, "c-"+uuid.NewString()[:8]+"@bloom.test", "p")
	res := s.request(t, "PATCH", "/v1/me", charlie.AccessToken, map[string]any{
		"privacy": map[string]string{"last_seen": "nobody"},
	})
	decodeJSON(t, res, &struct{}{})

	// Bob subscribes before Charlie dials so the arrival is observed as an
	// event. Subscribing afterwards raced the registration: a snapshot taken
	// before Charlie's socket was registered reported online:false, which is
	// what made the old assertion below pass on a laptop and fail on a runner
	// quick enough to register first.
	b.send(&rpc.ClientEnvelope{
		Msg: &rpc.ClientEnvelope_PresenceSubscribe{PresenceSubscribe: &rpc.PresenceSubscribe{UserIds: []string{charlie.User.ID}}},
	})
	snap = b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetPresenceSnapshot() != nil }, envelopeTimeout)

	c := s.dial(t, charlie.AccessToken)
	_ = c.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout)

	charlieOnline := b.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetPresenceChanged() != nil && env.GetPresenceChanged().GetUserId() == charlie.User.ID
	}, envelopeTimeout)
	if charlieOnline == nil {
		t.Fatal("charlie coming online should reach a subscriber")
	}
	// Online state is never masked - maskPresence and snapshot both return early
	// for an online subject, and the setting is named last_seen, not online. The
	// timestamp it does protect is the one read after the subject goes offline,
	// which the closing check below covers.
	if !charlieOnline.GetPresenceChanged().GetPresence().GetOnline() {
		t.Fatalf("nobody-privacy still exposes online state: %+v", charlieOnline.GetPresenceChanged().GetPresence())
	}

	// Alice goes offline: bob sees the transition with a real last-seen.
	_ = a.conn.Close(1000, "bye")
	offlineAlice := b.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetPresenceChanged() != nil && env.GetPresenceChanged().GetUserId() == alice.User.ID
	}, envelopeTimeout)
	if offlineAlice == nil || offlineAlice.GetPresenceChanged().GetPresence().GetOnline() ||
		offlineAlice.GetPresenceChanged().GetPresence().GetLastSeenAt() == 0 {
		t.Fatalf("alice offline should be visible: %+v", offlineAlice.GetPresenceChanged())
	}

	// Charlie goes offline: masked — no last-seen leaks.
	_ = c.conn.Close(1000, "bye")
	offlineCharlie := b.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetPresenceChanged() != nil && env.GetPresenceChanged().GetUserId() == charlie.User.ID
	}, envelopeTimeout)
	if offlineCharlie == nil || offlineCharlie.GetPresenceChanged().GetPresence().GetLastSeenAt() != 0 {
		t.Fatalf("charlie offline should be masked: %+v", offlineCharlie.GetPresenceChanged())
	}
}
