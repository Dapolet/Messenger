//go:build integration

package integration

import (
	"testing"
	"time"
)

func TestPushSubscriptionsAndTargets(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	ab := env.newDirect(t, a, b)

	endpoint := "https://push.example/subscription-abc"
	if err := env.db.UpsertPushSubscription(ctx, b.ID, endpoint, "pub-key", "auth-key"); err != nil {
		t.Fatalf("upsert subscription: %v", err)
	}
	subs, err := env.db.PushSubscriptionsForUser(ctx, b.ID)
	if err != nil {
		t.Fatalf("list subscriptions: %v", err)
	}
	if len(subs) != 1 || subs[0].Endpoint != endpoint || subs[0].P256dh != "pub-key" {
		t.Fatalf("subscriptions = %+v, want the single stored endpoint", subs)
	}
	if err := env.db.UpsertPushSubscription(ctx, b.ID, endpoint, "pub-key-2", "auth-key-2"); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	subs, _ = env.db.PushSubscriptionsForUser(ctx, b.ID)
	if len(subs) != 1 || subs[0].P256dh != "pub-key-2" {
		t.Fatalf("after re-upsert = %+v, want refreshed single row", subs)
	}

	targets, err := env.db.PushTargetsForChat(ctx, ab, a.ID, 100)
	if err != nil {
		t.Fatalf("push targets: %v", err)
	}
	if len(targets) != 1 || targets[0].UserID != b.ID {
		t.Fatalf("targets = %+v, want just B", targets)
	}
	if targets[0].MutedUntil != nil {
		t.Fatalf("target unexpectedly muted: %v", targets[0].MutedUntil)
	}

	until := time.Now().Add(time.Hour).UTC().Truncate(time.Millisecond)
	if err := env.chats.Mute(ctx, b.ID, ab, &until); err != nil {
		t.Fatalf("mute: %v", err)
	}
	targets, _ = env.db.PushTargetsForChat(ctx, ab, a.ID, 100)
	if len(targets) != 1 || targets[0].MutedUntil == nil || !targets[0].MutedUntil.Equal(until) {
		t.Fatalf("muted target = %+v, want muted_until %v", targets, until)
	}

	if err := env.db.DeletePushSubscription(ctx, b.ID, endpoint); err != nil {
		t.Fatalf("delete subscription: %v", err)
	}
	subs, _ = env.db.PushSubscriptionsForUser(ctx, b.ID)
	if len(subs) != 0 {
		t.Fatalf("subscriptions after delete = %+v, want none", subs)
	}
}
