//go:build e2e

package e2e

import (
	"net/http"
	"testing"
)

func TestPushSubscribeRoundTrip(t *testing.T) {
	s := start(t)
	alice := s.signUp(t, "push-alice@example.com", "Alice")

	// The VAPID public key is credentials-adjacent (it names the push
	// keypair the server signs with), so it now answers only to an
	// authenticated caller like the rest of /v1.
	res := s.request(t, "GET", "/v1/push/key", alice.AccessToken, nil)
	var key struct {
		PublicKey string `json:"publicKey"`
		Enabled   bool   `json:"enabled"`
	}
	decodeJSON(t, res, &key)
	if !key.Enabled || key.PublicKey == "" {
		t.Fatalf("push key = %+v, want enabled with a public key", key)
	}

	for _, endpoint := range []string{"http://127.0.0.1/private", "https://169.254.169.254/latest/meta-data", "https://fcm.googleapis.com.evil.test/a"} {
		res = s.request(t, "POST", "/v1/push/subscribe", alice.AccessToken, map[string]any{
			"endpoint": endpoint,
			"keys":     map[string]string{"p256dh": "pub", "auth": "auth"},
		})
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("unsafe endpoint %q: status = %d, want 400", endpoint, res.StatusCode)
		}
	}

	res = s.request(t, "POST", "/v1/push/subscribe", alice.AccessToken, map[string]any{
		"endpoint": "https://fcm.googleapis.com/abc",
	})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("subscribe (no keys) status = %d, want 400", res.StatusCode)
	}

	res = s.request(t, "POST", "/v1/push/subscribe", alice.AccessToken, map[string]any{
		"endpoint": "https://fcm.googleapis.com/abc",
		"keys":     map[string]string{"p256dh": "pub-1", "auth": "auth-1"},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("subscribe status = %d, want 200", res.StatusCode)
	}
	subs, err := s.db.PushSubscriptionsForUser(ctx, alice.User.ID)
	if err != nil {
		t.Fatalf("list subscriptions: %v", err)
	}
	if len(subs) != 1 || subs[0].Endpoint != "https://fcm.googleapis.com/abc" || subs[0].P256dh != "pub-1" {
		t.Fatalf("stored subscriptions = %+v, want the one just added", subs)
	}

	res = s.request(t, "POST", "/v1/push/subscribe", alice.AccessToken, map[string]any{
		"endpoint": "https://fcm.googleapis.com/abc",
		"keys":     map[string]string{"p256dh": "pub-2", "auth": "auth-2"},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("re-subscribe status = %d, want 200", res.StatusCode)
	}
	subs, _ = s.db.PushSubscriptionsForUser(ctx, alice.User.ID)
	if len(subs) != 1 || subs[0].P256dh != "pub-2" {
		t.Fatalf("after re-subscribe = %+v, want refreshed single row", subs)
	}

	res = s.request(t, "POST", "/v1/push/unsubscribe", alice.AccessToken, map[string]any{
		"endpoint": "https://fcm.googleapis.com/abc",
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("unsubscribe status = %d, want 200", res.StatusCode)
	}
	subs, _ = s.db.PushSubscriptionsForUser(ctx, alice.User.ID)
	if len(subs) != 0 {
		t.Fatalf("after unsubscribe = %+v, want none", subs)
	}
}
