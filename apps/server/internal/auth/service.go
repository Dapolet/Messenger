package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"bloom/server/internal/audit"
	"bloom/server/internal/config"
	"bloom/server/internal/observability"
	"bloom/server/internal/ratelimit"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
	"bloom/server/internal/users"
)

type DeviceInfo struct {
	Name      string
	Platform  string
	UserAgent string
	IP        string
	ID        string
}

type AuthResult struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresIn    int64     `json:"expires_in"`
	User         *rpc.User `json:"user"`
}

type SessionDTO struct {
	ID         string     `json:"id"`
	DeviceName string     `json:"device_name"`
	Platform   string     `json:"platform"`
	UserAgent  string     `json:"user_agent"`
	IP         string     `json:"ip"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSeen   time.Time  `json:"last_seen_at"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	IsCurrent  bool       `json:"is_current"`
	IsRevoked  bool       `json:"is_revoked"`
}

type AuthService struct {
	db      *store.DB
	rdb     *redis.Client
	cfg     *config.Config
	metrics *observability.Metrics
	users   *users.Service

	// auditor is optional and set after construction. It used to write straight
	// to the store through a private helper, which meant auth's five events were
	// invisible to the metrics that now count every other event.
	auditor audit.Recorder

	codePerDest *ratelimit.Limiter
	codePerIP   *ratelimit.Limiter
	verifyPerIP *ratelimit.Limiter
}

func New(db *store.DB, rdb *redis.Client, cfg *config.Config, metrics *observability.Metrics, users *users.Service) *AuthService {
	return &AuthService{
		db:          db,
		rdb:         rdb,
		cfg:         cfg,
		metrics:     metrics,
		users:       users,
		codePerDest: ratelimit.New(rdb, "rl:code:dest", 3, 5*time.Minute),
		codePerIP:   ratelimit.New(rdb, "rl:code:ip", 10, 10*time.Minute),
		verifyPerIP: ratelimit.New(rdb, "rl:verify:ip", 10, 10*time.Minute),
	}
}

// SetAuditor wires the audit recorder in after construction.
func (s *AuthService) SetAuditor(a audit.Recorder) { s.auditor = a }

// sessionKey is the Redis key caching session liveness for authenticated paths.
func sessionKey(sessionID string) string { return "auth:session:" + sessionID }

// userIDKey caches user rows for authenticated request pipelines.
func userIDKey(userID string) string { return "auth:user:" + userID }

// RequestCode issues a one-time code to an email/phone. Errors are deliberately
// generic to the caller; granularity lives in the server logs/metrics.
func (s *AuthService) RequestCode(ctx context.Context, rawDest, kind, ip string) error {
	dest := NormalizeDestination(kind, rawDest)
	if !IsValidDestination(kind, dest) {
		return ErrInvalidDestination
	}
	if ok, _, err := s.codePerIP.Allow(ctx, ip); err != nil || !ok {
		if err != nil {
			return err
		}
		return errRateLimit
	}
	if ok, _, err := s.codePerDest.Allow(ctx, dest); err != nil || !ok {
		if err != nil {
			return err
		}
		return errRateLimit
	}
	if err := s.db.DeleteStaleLoginCodes(ctx, dest, kind); err != nil {
		return fmt.Errorf("auth: clear stale codes: %w", err)
	}
	n, err := s.db.CountRecentCodes(ctx, dest, kind, 5*time.Minute)
	if err != nil {
		return fmt.Errorf("auth: count codes: %w", err)
	}
	if n >= 3 {
		return ErrTooManyCodes
	}

	code, err := generateCode()
	if err != nil {
		return err
	}
	if err := s.db.InsertLoginCode(ctx, dest, kind, s.codeHMAC(code), otpTTL); err != nil {
		return fmt.Errorf("auth: store code: %w", err)
	}

	// The destination is the subject, and that is the point: without it there is
	// no trace at all of an address book being walked, one request-code call per
	// address and no two requests for the same person.
	//
	// This is the one audit row an unauthenticated caller can provoke, so it is
	// bounded by the same ceilings as the code itself -- three per destination
	// and ten per address per ten minutes, in Redis, checked above. The rejected
	// paths deliberately do NOT write a row: letting an attacker who has already
	// exhausted their budget also spend database writes would turn the audit log
	// into the amplification target it exists to help investigate. The rate-limit
	// counter is the signal there, not the log.
	//
	// The destination is also the log's only personal data beyond the caller's
	// address, so it inherits the retention story of the users table: a deployment
	// that has to answer "delete this person's data" has to answer it here too.
	s.record(ctx, audit.Entry{
		Action:     audit.ActionCodeRequested,
		TargetKind: audit.TargetSignIn,
		TargetID:   dest,
		Detail:     map[string]any{"kind": kind},
		IP:         ip,
	})
	if kind == "email" {
		if err := s.sendOTPEmail(dest, code); err != nil {
			slog.Warn("auth: otp email delivery failed", "destination", dest, "error", err)
		}
	} else {
		// Phone delivery (SMS gateway) arrives in Phase 2; the code is issued
		// and verified normally but never written to the log stream -- a code
		// there is an account takeover for anyone with log access.
		slog.Warn("auth: phone code delivery not yet wired", "destination", dest)
	}
	// OTPDevPrint exists so a bare dev shell can sign in without a mail
	// server. The emitted code is the only way development and the e2e suite
	// recover a one-time code -- the login_codes table stores an HMAC, not the
	// plaintext -- and the flag itself is forced off in production
	// (config.validateProduction), so the code cannot reach a prod log stream.
	if s.cfg.OTPDevPrint && kind == "email" {
		slog.Info("auth: otp code", "destination", dest, "code", code)
	}
	return nil
}

// VerifyCode exchanges a code for tokens; first login auto-registers the user.
func (s *AuthService) VerifyCode(ctx context.Context, rawDest, kind, code, ip string, dev DeviceInfo) (*AuthResult, error) {
	dest := NormalizeDestination(kind, rawDest)
	if !IsValidDestination(kind, dest) {
		return nil, ErrInvalidDestination
	}
	if ok, _, err := s.verifyPerIP.Allow(ctx, ip); err != nil || !ok {
		if err != nil {
			return nil, err
		}
		return nil, errRateLimit
	}
	if !IsValidCode(code) {
		return nil, ErrInvalidCode
	}

	lc, err := s.db.LatestLoginCode(ctx, dest, kind)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidCode
	}
	if err != nil {
		return nil, err
	}
	if time.Now().After(lc.ExpiresAt) {
		if err := s.db.ConsumeLoginCode(ctx, lc.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("auth: clear expired code: %w", err)
		}
		return nil, ErrCodeExpired
	}
	if lc.Attempts >= 5 {
		return nil, ErrTooManyAttempts
	}

	expected := s.codeHMAC(code)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(lc.Hash)) != 1 {
		_ = s.db.IncrementLoginAttempts(ctx, lc.ID)
		s.metrics.AuthFailures.Inc()
		// A wrong code is the only brute-force signal that was leaving no trace:
		// the metrics counted it and the log said nothing, so "was this address
		// being guessed at last Tuesday" had no answer. The attempt counter is in
		// the detail because a single failure is noise and the fifth is not.
		s.record(ctx, audit.Entry{
			Action:     audit.ActionCodeFailed,
			TargetKind: audit.TargetSignIn,
			TargetID:   dest,
			Detail:     map[string]any{"kind": kind, "attempts": lc.Attempts + 1},
			IP:         ip,
		})
		return nil, ErrInvalidCode
	}
	if err := s.db.ConsumeLoginCode(ctx, lc.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrInvalidCode
		}
		return nil, err
	}

	user, err := s.db.EnsureUserByPrincipal(ctx, kind, dest, displayFromDestination(kind, dest))
	if err != nil {
		return nil, fmt.Errorf("auth: ensure user: %w", err)
	}
	res, err := s.openSession(ctx, user, dev)
	if err != nil {
		return nil, err
	}
	s.metrics.AuthLogins.Inc()
	s.record(ctx, audit.Entry{
		Actor:  user.ID,
		Action: audit.ActionLogin,
		Detail: map[string]any{"kind": kind},
		IP:     ip,
	})
	return res, nil
}

// defaultRefreshReuseWindow applies when the operator left
// BLOOM_REFRESH_TOKEN_REUSE_WINDOW unset: 30 seconds is long enough for a
// second tab's racing refresh to land, short enough that a stolen token stops
// working almost immediately.
const defaultRefreshReuseWindow = 30 * time.Second

// reuseWindow returns how long a displaced verifier stays spendable.
func (s *AuthService) reuseWindow() time.Duration {
	if s.cfg.RefreshReuseWindow > 0 {
		return s.cfg.RefreshReuseWindow
	}
	return defaultRefreshReuseWindow
}

// Refresh rotates the refresh token and returns a fresh token pair.
func (s *AuthService) Refresh(ctx context.Context, refreshToken, ip string, dev DeviceInfo) (*AuthResult, error) {
	sess, err := s.db.SessionByRefreshLookup(ctx, lookupHash(refreshToken))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidToken
	}
	if err != nil {
		return nil, err
	}
	if sess.Status != "active" {
		return nil, ErrSessionRevoked
	}
	if sess.ExpiresAt != nil && time.Now().After(*sess.ExpiresAt) {
		return nil, ErrInvalidToken
	}
	if !verifyRefreshToken(refreshToken, sess.RefreshHash) {
		// The presented token is the disabled one (another tab raced this
		// rotation). Accept it within the reuse window and rotate forward
		// rather than signing the holder out; anything else is a wrong or
		// stolen token.
		reused := sess.PreviousRefreshAt != nil &&
			time.Since(*sess.PreviousRefreshAt) <= s.reuseWindow() &&
			verifyRefreshToken(refreshToken, sess.PreviousRefreshHash)
		if !reused {
			s.metrics.AuthFailures.Inc()
			return nil, ErrInvalidToken
		}
		s.record(ctx, audit.Entry{
			Actor:   sess.UserID,
			Session: sess.ID,
			Action:  audit.ActionRefreshReuse,
			IP:      ip,
		})
	}

	user, err := s.db.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return nil, ErrInvalidToken
	}

	newToken, err := newRefreshToken()
	if err != nil {
		return nil, err
	}
	newHash, err := hashRefreshToken(newToken)
	if err != nil {
		return nil, err
	}
	// The verifier that was current before this rotation becomes the reused one:
	// that is the presented token on the normal path and the just-superceded one
	// on the reuse path, and in both cases its lookup/verifier are what the row
	// held as "current" when the request arrived.
	if err := s.db.RotateSessionToken(ctx, sess.ID, sess.RefreshLookup, sess.RefreshHash, lookupHash(newToken), newHash); err != nil {
		return nil, fmt.Errorf("auth: rotate session: %w", err)
	}
	s.cacheSession(ctx, sess.ID, user.ID)
	s.record(ctx, audit.Entry{
		Actor:   user.ID,
		Session: sess.ID,
		Action:  audit.ActionRefresh,
		IP:      ip,
	})

	res := &AuthResult{
		RefreshToken: newToken,
		User:         users.ToProto(user, true),
	}
	access, exp, err := s.signAccessToken(user.ID, sess.ID)
	if err != nil {
		return nil, err
	}
	res.AccessToken = access
	res.ExpiresIn = int64(time.Until(exp).Seconds())
	s.metrics.AuthLogins.Inc()
	return res, nil
}

func (s *AuthService) openSession(ctx context.Context, user *store.User, dev DeviceInfo) (*AuthResult, error) {
	token, err := newRefreshToken()
	if err != nil {
		return nil, err
	}
	hash, err := hashRefreshToken(token)
	if err != nil {
		return nil, err
	}
	expiresAt := time.Now().Add(s.cfg.RefreshTokenTTL)

	// A stable device id lets a repeated login reuse the device's existing
	// active session (rotating its verifier in place) instead of minting a
	// duplicate row. Different device ids still open distinct sessions.
	if dev.ID != "" {
		existing, err := s.db.ActiveSessionByDevice(ctx, user.ID, dev.ID)
		switch {
		case err == nil:
			reuse := &store.Session{
				DeviceName: dev.Name,
				Platform:   dev.Platform,
				UserAgent:  dev.UserAgent,
				IP:         dev.IP,
			}
			if err := s.db.ReactivateSession(ctx, existing.ID, lookupHash(token), hash, &expiresAt, *reuse); err != nil {
				return nil, fmt.Errorf("auth: reuse session: %w", err)
			}
			access, exp, err := s.signAccessToken(user.ID, existing.ID)
			if err != nil {
				return nil, err
			}
			s.cacheSession(ctx, existing.ID, user.ID)
			return &AuthResult{
				AccessToken:  access,
				RefreshToken: token,
				ExpiresIn:    int64(time.Until(exp).Seconds()),
				User:         users.ToProto(user, true),
			}, nil
		case !errors.Is(err, store.ErrNotFound):
			return nil, fmt.Errorf("auth: lookup session: %w", err)
		}
	}

	sess := &store.Session{
		UserID:        user.ID,
		DeviceName:    dev.Name,
		Platform:      dev.Platform,
		UserAgent:     dev.UserAgent,
		IP:            dev.IP,
		DeviceID:      dev.ID,
		RefreshLookup: lookupHash(token),
		RefreshHash:   hash,
		ExpiresAt:     &expiresAt,
	}
	if err := s.db.CreateSession(ctx, sess); err != nil {
		return nil, fmt.Errorf("auth: create session: %w", err)
	}

	access, exp, err := s.signAccessToken(user.ID, sess.ID)
	if err != nil {
		return nil, err
	}
	s.cacheSession(ctx, sess.ID, user.ID)
	return &AuthResult{
		AccessToken:  access,
		RefreshToken: token,
		ExpiresIn:    int64(time.Until(exp).Seconds()),
		User:         users.ToProto(user, true),
	}, nil
}

// ResolveSession returns the authenticated user id for a live session, or an
// error when the session is revoked/missing. Redis caches liveness.
func (s *AuthService) ResolveSession(ctx context.Context, sessionID string) (string, error) {
	if uid, err := s.rdb.Get(ctx, sessionKey(sessionID)).Result(); err == nil && uid != "" {
		return uid, nil
	}
	sess, err := s.db.SessionByID(ctx, sessionID)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrInvalidToken
	}
	if err != nil {
		return "", err
	}
	if sess.Status != "active" {
		return "", ErrSessionRevoked
	}
	s.cacheSession(ctx, sess.ID, sess.UserID)
	return sess.UserID, nil
}

// cacheSession records session liveness; both user id and an expiry keep
// revoked sessions from lingering beyond one hour.
func (s *AuthService) cacheSession(ctx context.Context, sessionID, userID string) {
	if err := s.rdb.Set(ctx, sessionKey(sessionID), userID, 1*time.Hour).Err(); err != nil {
		slog.Warn("auth: session cache write failed", "error", err)
	}
}

// ClearSessionCache invalidates a session's cached liveness (on revoke).
func (s *AuthService) ClearSessionCache(ctx context.Context, sessionID string) {
	if err := s.rdb.Del(ctx, sessionKey(sessionID)).Err(); err != nil {
		slog.Warn("auth: session cache clear failed", "error", err)
	}
}

// ListSessions returns the caller's sessions; the given sessionID is marked
// current so the UI can highlight this device.
func (s *AuthService) ListSessions(ctx context.Context, userID, currentSessionID string) ([]SessionDTO, error) {
	rows, err := s.db.ListSessions(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]SessionDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, SessionDTO{
			ID:         r.ID,
			DeviceName: r.DeviceName,
			Platform:   r.Platform,
			UserAgent:  r.UserAgent,
			IP:         r.IP,
			CreatedAt:  r.CreatedAt,
			LastSeen:   r.LastSeenAt,
			ExpiresAt:  r.ExpiresAt,
			IsCurrent:  r.ID == currentSessionID,
			IsRevoked:  r.Status != "active",
		})
	}
	return out, nil
}

// Revoke revokes a session; ok=false when it wasn't found/active.
func (s *AuthService) Revoke(ctx context.Context, userID, sessionID string) (bool, error) {
	ok, err := s.db.RevokeSession(ctx, sessionID, userID)
	if err != nil {
		return false, err
	}
	if ok {
		s.ClearSessionCache(ctx, sessionID)
		s.metrics.SessionRevokes.Inc()
		s.record(ctx, audit.Entry{
			Actor:   userID,
			Session: sessionID,
			Action:  audit.ActionSessionRevoke,
		})
	}
	return ok, nil
}

// Logout removes the caller's current session so it disappears from the device
// list instead of accumulating as revoked rows across logout/login cycles.
func (s *AuthService) Logout(ctx context.Context, userID, sessionID string) (bool, error) {
	ok, err := s.db.DeleteSession(ctx, sessionID, userID)
	if err != nil {
		return false, err
	}
	if ok {
		s.ClearSessionCache(ctx, sessionID)
		s.metrics.SessionRevokes.Inc()
		s.record(ctx, audit.Entry{
			Actor:   userID,
			Session: sessionID,
			Action:  audit.ActionSessionLogout,
		})
	}
	return ok, nil
}

// record appends one audit event. The write is deliberately not the caller's
// problem: a failure must not fail a login, a refresh or a logout.
func (s *AuthService) record(ctx context.Context, e audit.Entry) {
	audit.Record(ctx, s.auditor, e)
}

// displayFromDestination derives a friendly initial display name.
func displayFromDestination(kind, dest string) string {
	if kind == "email" {
		local := strings.SplitN(dest, "@", 2)[0]
		if local != "" {
			return strings.ToUpper(local[:1]) + local[1:]
		}
	}
	return "User " + dest
}

// errRateLimit is an internal sentinel mapped to HTTP 429 by handlers.
var errRateLimit = errors.New("auth: rate limited")

// IsRateLimit reports whether err is any of the throttling sentinels.
func IsRateLimit(err error) bool {
	return errors.Is(err, errRateLimit) || errors.Is(err, ErrTooManyCodes) || errors.Is(err, ErrTooManyAttempts)
}
