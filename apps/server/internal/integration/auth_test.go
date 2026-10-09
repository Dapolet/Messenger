//go:build integration

package integration

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"bloom/server/internal/auth"
	"bloom/server/internal/config"
)

// device returns a stable DeviceInfo for a test identity.
func device(name, ip string) auth.DeviceInfo {
	return auth.DeviceInfo{Name: name, Platform: "it", UserAgent: "integration", IP: ip}
}

// deviceID attaches the installation-scoped id that keyed logins push.
func deviceID(id string, name, ip string) auth.DeviceInfo {
	return auth.DeviceInfo{Name: name, Platform: "it", UserAgent: "integration", IP: ip, ID: id}
}

// TestSameDeviceReusesSession regresses "devices duplicating when logging in
// from the same device": a repeated login carrying the same device id must
// rotate the existing active session instead of minting a new row.
func TestSameDeviceReusesSession(t *testing.T) {
	ctx := t.Context()
	env := infra(t)

	dest := "device-" + uuid.NewString()[:8] + "@bloom.test"
	env.issueCode(t, dest)
	ip := "203.0.113.40"

	first, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, deviceID("d1", "primary", ip))
	if err != nil {
		t.Fatalf("VerifyCode (first login): %v", err)
	}
	sid1 := env.sessionOf(t, first)
	if sid1 == "" {
		t.Fatal("first login returned no session id")
	}

	env.issueCode(t, dest)
	second, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, deviceID("d1", "primary", ip))
	if err != nil {
		t.Fatalf("VerifyCode (same device, 2nd login): %v", err)
	}
	if sid2 := env.sessionOf(t, second); sid2 != sid1 {
		t.Fatalf("same-device relogin minted a new session: got %q want %q", sid2, sid1)
	}

	// Reusing the session rotates its verifier: the first login's refresh
	// token is retired once the 2nd login re-keys the same row.
	if _, err := env.auth.Refresh(ctx, first.RefreshToken, ip, device("primary", ip)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("reused rotated refresh token: err = %v, want ErrInvalidToken", err)
	}

	sessions, err := env.auth.ListSessions(ctx, first.User.Id, env.sessionOf(t, second))
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("ListSessions len = %d, want 1 (same device collapsed)", len(sessions))
	}

	// A different device id still opens a separate session.
	env.issueCode(t, dest)
	third, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, deviceID("d2", "laptop", ip))
	if err != nil {
		t.Fatalf("VerifyCode (2nd device): %v", err)
	}
	sessions, err = env.auth.ListSessions(ctx, first.User.Id, env.sessionOf(t, third))
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("ListSessions len = %d, want 2 after second device", len(sessions))
	}
}

// TestLogoutRemovesSessionAndAvoidsDuplicates covers sign-out cleanup: logout
// removes the current session row (so it disappears from the device list), the
// old access/refresh tokens stop working, and a re-login from the same device
// yields exactly one fresh session instead of stacking duplicates.
func TestLogoutRemovesSessionAndAvoidsDuplicates(t *testing.T) {
	ctx := t.Context()
	env := infra(t)

	dest := "logout-" + uuid.NewString()[:8] + "@bloom.test"
	ip := "203.0.113.50"

	env.issueCode(t, dest)
	first, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, deviceID("d1", "primary", ip))
	if err != nil {
		t.Fatalf("VerifyCode (first login): %v", err)
	}
	sid1 := env.sessionOf(t, first)

	// Sign out removes the row outright.
	ok, err := env.auth.Logout(ctx, first.User.Id, sid1)
	if err != nil || !ok {
		t.Fatalf("Logout = %v, %v", ok, err)
	}
	if _, err := env.auth.ResolveSession(ctx, sid1); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("ResolveSession after logout = %v, want ErrInvalidToken (row removed)", err)
	}
	sessions, err := env.auth.ListSessions(ctx, first.User.Id, sid1)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 0 {
		t.Fatalf("ListSessions len = %d, want 0 after logout", len(sessions))
	}
	if _, err := env.auth.Refresh(ctx, first.RefreshToken, ip, device("primary", ip)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("old refresh after logout: err = %v, want ErrInvalidToken", err)
	}

	// Re-login on the same device: exactly one fresh session, no duplicates.
	env.issueCode(t, dest)
	second, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, deviceID("d1", "primary", ip))
	if err != nil {
		t.Fatalf("VerifyCode (re-login): %v", err)
	}
	sid2 := env.sessionOf(t, second)
	sessions, err = env.auth.ListSessions(ctx, first.User.Id, sid2)
	if err != nil {
		t.Fatalf("ListSessions (re-login): %v", err)
	}
	if len(sessions) != 1 {
		t.Fatalf("ListSessions len = %d, want 1 after re-login (no duplicates)", len(sessions))
	}
}

func (e *testEnv) sessionOf(t *testing.T, res *auth.AuthResult) string {
	t.Helper()
	claims, err := e.auth.ParseAccessToken(res.AccessToken)
	if err != nil {
		t.Fatalf("ParseAccessToken: %v", err)
	}
	return claims.SessionID
}

func TestVerifyCodeLifecycleAndSessions(t *testing.T) {
	env := infra(t)
	dest := "verify-" + uuid.NewString()[:8] + "@bloom.test"
	ip := "203.0.113.11"

	env.issueCode(t, dest)
	res, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, device("primary", ip))
	if err != nil {
		t.Fatalf("VerifyCode: %v", err)
	}
	var remainingCodes int
	if err := env.db.Pool.QueryRow(ctx,
		`select count(*) from login_codes where destination = $1`, dest).Scan(&remainingCodes); err != nil {
		t.Fatalf("count login codes: %v", err)
	}
	if remainingCodes != 0 {
		t.Fatalf("remaining login codes = %d, want 0 after verification", remainingCodes)
	}
	if res.User.Id == "" || res.AccessToken == "" || res.RefreshToken == "" {
		t.Fatal("VerifyCode returned empty identity/tokens")
	}

	claims, err := env.auth.ParseAccessToken(res.AccessToken)
	if err != nil {
		t.Fatalf("ParseAccessToken: %v", err)
	}
	if claims.Subject != res.User.Id || claims.SessionID == "" {
		t.Fatalf("claims = sub %q sid %q, want sub %q", claims.Subject, claims.SessionID, res.User.Id)
	}
	if uid, err := env.auth.ResolveSession(ctx, claims.SessionID); err != nil || uid != res.User.Id {
		t.Fatalf("ResolveSession(%s) = %q, %v", claims.SessionID, uid, err)
	}

	// Second device opens a second session; consumed code must not replay.
	if _, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, device("secondary", ip)); !errors.Is(err, auth.ErrInvalidCode) {
		t.Fatalf("replayed code: err = %v, want ErrInvalidCode", err)
	}

	ip2 := "203.0.113.12"
	env.issueCode(t, dest)
	res2, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip2, device("secondary", ip2))
	if err != nil {
		t.Fatalf("VerifyCode (2nd device): %v", err)
	}

	claims2, err := env.auth.ParseAccessToken(res2.AccessToken)
	if err != nil {
		t.Fatalf("ParseAccessToken (2nd device): %v", err)
	}

	sessions, err := env.auth.ListSessions(ctx, res.User.Id, claims2.SessionID)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("ListSessions len = %d, want 2", len(sessions))
	}
	active := 0
	current := false
	for _, s := range sessions {
		if !s.IsRevoked {
			active++
		}
		if s.IsCurrent {
			current = true
		}
	}
	if active != 2 || !current {
		t.Fatalf("active = %d current = %v, want 2 active with one current", active, current)
	}

	// Revoke kills the session; its access token stops resolving.
	revoked, err := env.auth.Revoke(ctx, res.User.Id, claims.SessionID)
	if err != nil || !revoked {
		t.Fatalf("Revoke = %v, %v", revoked, err)
	}
	if _, err := env.auth.ResolveSession(ctx, claims.SessionID); !errors.Is(err, auth.ErrSessionRevoked) {
		t.Fatalf("ResolveSession after revoke = %v, want ErrSessionRevoked", err)
	}

	// Refresh token rotates: old refresh unusable, new pair works.
	refreshed, err := env.auth.Refresh(ctx, res2.RefreshToken, ip2, device("secondary-rotated", ip2))
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if refreshed.RefreshToken == res2.RefreshToken {
		t.Fatal("refresh did not rotate token")
	}
	// The token Refresh just displaced is still within its reuse window, so a
	// second holder of the old token -- a racing tab, a reconnecting client --
	// refreshes forward on the SAME row instead of being signed out.
	reuse, err := env.auth.Refresh(ctx, res2.RefreshToken, ip2, device("secondary", ip2))
	if err != nil {
		t.Fatalf("refresh with displaced token: %v", err)
	}
	if reuse.RefreshToken == res2.RefreshToken || reuse.RefreshToken == refreshed.RefreshToken {
		t.Fatal("reuse refresh did not rotate forward to a new token")
	}
	if claims3, err := env.auth.ParseAccessToken(refreshed.AccessToken); err != nil || claims3.SessionID != claims2.SessionID {
		t.Fatalf("rotated access token: sid %q err %v, want sid %q", claims3.SessionID, err, claims2.SessionID)
	}
	if claims4, err := env.auth.ParseAccessToken(reuse.AccessToken); err != nil || claims4.SessionID != claims2.SessionID {
		t.Fatalf("reuse access token: sid %q err %v, want sid %q", claims4.SessionID, err, claims2.SessionID)
	}
}

// TestConcurrentRefreshReuseWindow is the multi-tab rotation guard: two clients
// of one device share a single session row and both hold the same refresh
// token. The first rotation displaces the shared token; the second holder's
// refresh must land inside the reuse window and rotate forward on the same row,
// not get signed out. Once the window passes, the displaced token is rejected
// so a stolen one stops working.
func TestConcurrentRefreshReuseWindow(t *testing.T) {
	ctx := t.Context()
	env := infra(t)

	dest := "reuse-" + uuid.NewString()[:8] + "@bloom.test"
	env.issueCode(t, dest)
	ip := "203.0.113.61"

	first, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, deviceID("tab-duo", "tab1", ip))
	if err != nil {
		t.Fatalf("VerifyCode: %v", err)
	}
	shared := first.RefreshToken
	sid := env.sessionOf(t, first)

	// Tab A refreshes first; the shared token becomes the displaced verifier.
	a, err := env.auth.Refresh(ctx, shared, ip, device("tab-a", ip))
	if err != nil {
		t.Fatalf("tab A refresh: %v", err)
	}
	if a.RefreshToken == shared {
		t.Fatal("tab A refresh did not rotate")
	}

	// Tab B still holds the shared token: benign concurrent refresh, same row.
	b, err := env.auth.Refresh(ctx, shared, ip, device("tab-b", ip))
	if err != nil {
		t.Fatalf("tab B refresh sharing the displaced token: %v", err)
	}
	ca, err := env.auth.ParseAccessToken(a.AccessToken)
	if err != nil {
		t.Fatalf("parse tab A token: %v", err)
	}
	cb, err := env.auth.ParseAccessToken(b.AccessToken)
	if err != nil {
		t.Fatalf("parse tab B token: %v", err)
	}
	if ca.SessionID != sid || cb.SessionID != sid {
		t.Fatalf("session drifted: A=%q B=%q want %q", ca.SessionID, cb.SessionID, sid)
	}

	// Window expiry: a purpose-built service with a sub-second window proves the
	// displaced token is rejected once the window passes, without the 30s default
	// sleeping the suite. A fresh device id keeps this second login on its own row.
	tiny := auth.New(env.db, env.rdb, &config.Config{
		AppEnv:             "test",
		JWTSecret:          []byte(testJWTSecret),
		OTPHMACSecret:      []byte(testOTPSecret),
		AccessTokenTTL:     15 * time.Minute,
		RefreshTokenTTL:    24 * time.Hour,
		RefreshReuseWindow: 200 * time.Millisecond,
	}, env.metrics, env.users)

	env.issueCode(t, dest)
	fresh, err := tiny.VerifyCode(ctx, dest, "email", testCode, ip, deviceID("expiry-tab", "primary", ip))
	if err != nil {
		t.Fatalf("tiny-env VerifyCode: %v", err)
	}
	if _, err := tiny.Refresh(ctx, fresh.RefreshToken, ip, device("expiry-a", ip)); err != nil {
		t.Fatalf("expiry-a refresh: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if _, err := tiny.Refresh(ctx, fresh.RefreshToken, ip, device("expiry-b", ip)); !errors.Is(err, auth.ErrInvalidToken) {
		t.Fatalf("displaced token after the reuse window: err = %v, want ErrInvalidToken", err)
	}
}

func TestVerifyCodeWrongAttemptsLockout(t *testing.T) {
	env := infra(t)
	dest := "lockout-" + uuid.NewString()[:8] + "@bloom.test"
	ip := "203.0.113.21"

	env.issueCode(t, dest)
	for i := 0; i < 5; i++ {
		if _, err := env.auth.VerifyCode(ctx, dest, "email", "111111", ip, device("a", ip)); !errors.Is(err, auth.ErrInvalidCode) {
			t.Fatalf("wrong attempt %d: err = %v, want ErrInvalidCode", i+1, err)
		}
	}
	if _, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, device("a", ip)); !errors.Is(err, auth.ErrTooManyAttempts) {
		t.Fatalf("6th verify: err = %v, want ErrTooManyAttempts", err)
	}
}

func TestVerifyCodeExpired(t *testing.T) {
	env := infra(t)
	dest := "expired-" + uuid.NewString()[:8] + "@bloom.test"
	ip := "203.0.113.22"

	mac := hmacFor(testCode)
	if err := env.db.InsertLoginCode(ctx, dest, "email", mac, -1*time.Minute); err != nil {
		t.Fatalf("InsertLoginCode: %v", err)
	}
	if _, err := env.auth.VerifyCode(ctx, dest, "email", testCode, ip, device("a", ip)); !errors.Is(err, auth.ErrCodeExpired) {
		t.Fatalf("expired verify: err = %v, want ErrCodeExpired", err)
	}
}

func TestRequestCodeRateLimitAndTooMany(t *testing.T) {
	env := infra(t)

	// Three mints are fine; a fourth trips the destination limiter.
	dest := "ratelimit-" + uuid.NewString()[:8] + "@bloom.test"
	ip := "203.0.113.31"
	for i := 0; i < 3; i++ {
		if err := env.auth.RequestCode(ctx, dest, "email", ip); err != nil {
			t.Fatalf("RequestCode %d: %v", i+1, err)
		}
	}
	if err := env.auth.RequestCode(ctx, dest, "email", ip); !auth.IsRateLimit(err) {
		t.Fatalf("4th RequestCode: err = %v, want rate limit", err)
	}

	// Pre-existing codes (bypassed limiter) trip CountRecentCodes.
	dest2 := "toomany-" + uuid.NewString()[:8] + "@bloom.test"
	ip2 := "203.0.113.32"
	code := hmacFor(testCode)
	for i := 0; i < 3; i++ {
		if err := env.db.InsertLoginCode(ctx, dest2, "email", code, 10*time.Minute); err != nil {
			t.Fatalf("InsertLoginCode: %v", err)
		}
	}
	if err := env.auth.RequestCode(ctx, dest2, "email", ip2); !errors.Is(err, auth.ErrTooManyCodes) {
		t.Fatalf("RequestCode with 3 live codes: err = %v, want ErrTooManyCodes", err)
	}

	dest3 := "cleanup-" + uuid.NewString()[:8] + "@bloom.test"
	ip3 := "203.0.113.33"
	if err := env.db.InsertLoginCode(ctx, dest3, "email", code, 10*time.Minute); err != nil {
		t.Fatalf("InsertLoginCode cleanup case: %v", err)
	}
	var id string
	if err := env.db.Pool.QueryRow(ctx,
		`select id::text from login_codes where destination = $1`, dest3).Scan(&id); err != nil {
		t.Fatalf("find cleanup code: %v", err)
	}
	if err := env.db.ConsumeLoginCode(ctx, id); err != nil {
		t.Fatalf("consume cleanup code: %v", err)
	}
	if err := env.auth.RequestCode(ctx, dest3, "email", ip3); err != nil {
		t.Fatalf("RequestCode after consumed code cleanup: %v", err)
	}

	// Garbage destinations never mint anything.
	if err := env.auth.RequestCode(ctx, "not-an-email", "email", ip2); !errors.Is(err, auth.ErrInvalidDestination) {
		t.Fatalf("invalid destination: err = %v, want ErrInvalidDestination", err)
	}
}
