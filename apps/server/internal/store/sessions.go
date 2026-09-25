package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type Session struct {
	ID            string
	UserID        string
	DeviceName    string
	Platform      string
	UserAgent     string
	IP            string
	RefreshLookup string
	RefreshHash   string
	Status        string
	CreatedAt     time.Time
	LastSeenAt    time.Time
	ExpiresAt     *time.Time
	RevokedAt     *time.Time
	DeviceID      string
}

func scanSession(row pgx.Row) (*Session, error) {
	var s Session
	var ip, deviceID *string
	var expiresAt, revokedAt *time.Time
	err := row.Scan(&s.ID, &s.UserID, &s.DeviceName, &s.Platform, &s.UserAgent,
		&ip, &s.RefreshLookup, &s.RefreshHash, &s.Status, &s.CreatedAt, &s.LastSeenAt,
		&expiresAt, &revokedAt, &deviceID)
	if err != nil {
		return nil, err
	}
	if ip != nil {
		s.IP = *ip
	}
	if deviceID != nil {
		s.DeviceID = *deviceID
	}
	s.ExpiresAt, s.RevokedAt = expiresAt, revokedAt
	return &s, nil
}

const sessionColumns = `s.id::text, s.user_id::text, s.device_name, s.platform, s.user_agent,
	s.ip::text, s.refresh_token_lookup, s.refresh_token_hash, s.status,
	s.created_at, s.last_seen_at, s.expires_at, s.revoked_at, s.device_id`

// CreateSession inserts a session and fills its generated id.
func (db *DB) CreateSession(ctx context.Context, s *Session) error {
	return db.Pool.QueryRow(ctx, `
		insert into auth_sessions
			(user_id, device_name, platform, user_agent, ip, device_id,
			 refresh_token_lookup, refresh_token_hash, expires_at)
		values ($1::uuid, $2, $3, $4, $5::inet, $6, $7, $8, $9)
		returning id::text`,
		s.UserID, s.DeviceName, s.Platform, s.UserAgent, s.IP, s.DeviceID,
		s.RefreshLookup, s.RefreshHash, s.ExpiresAt).Scan(&s.ID)
}

// ActiveSessionByDevice returns the caller's live session for a given device id,
// or ErrNotFound when the device has no active, unexpired session to reuse.
func (db *DB) ActiveSessionByDevice(ctx context.Context, userID, deviceID string) (*Session, error) {
	s, err := scanSession(db.Pool.QueryRow(ctx, `
		select `+sessionColumns+` from auth_sessions s
		where s.user_id = $1::uuid and s.device_id = $2
			and s.status = 'active'
			and (s.expires_at is null or s.expires_at > now())`, userID, deviceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

// ReactivateSession re-keys an existing session with a fresh verifier and
// refreshes its device metadata, keeping a single row per physical device.
func (db *DB) ReactivateSession(ctx context.Context, sessionID string, newLookup, newHash string, expiresAt *time.Time, dev Session) error {
	_, err := db.Pool.Exec(ctx, `
		update auth_sessions
		set device_name = $2, platform = $3, user_agent = $4, ip = $5::inet,
			refresh_token_lookup = $6, refresh_token_hash = $7,
			status = 'active', revoked_at = null, expires_at = $8, last_seen_at = now()
		where id = $1::uuid`,
		sessionID, dev.DeviceName, dev.Platform, dev.UserAgent, dev.IP,
		newLookup, newHash, expiresAt)
	return err
}

func (db *DB) SessionByTokenLookup(ctx context.Context, lookup string) (*Session, error) {
	s, err := scanSession(db.Pool.QueryRow(ctx, `
		select `+sessionColumns+` from auth_sessions s where s.refresh_token_lookup = $1`, lookup))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

func (db *DB) SessionByID(ctx context.Context, id string) (*Session, error) {
	s, err := scanSession(db.Pool.QueryRow(ctx, `
		select `+sessionColumns+` from auth_sessions s where s.id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

// RotateSessionToken replaces the refresh verifier during rotation. Old token
// stays valid until rotation; only one live token exists per session row.
func (db *DB) RotateSessionToken(ctx context.Context, sessionID, newLookup, newHash string) error {
	_, err := db.Pool.Exec(ctx, `
		update auth_sessions
		set refresh_token_lookup = $2, refresh_token_hash = $3, last_seen_at = now()
		where id = $1::uuid`, sessionID, newLookup, newHash)
	return err
}

func (db *DB) TouchSession(ctx context.Context, sessionID string) error {
	_, err := db.Pool.Exec(ctx,
		`update auth_sessions set last_seen_at = now() where id = $1::uuid`, sessionID)
	return err
}

func (db *DB) ListSessions(ctx context.Context, userID string) ([]Session, error) {
	rows, err := db.Pool.Query(ctx, `
		select `+sessionColumns+` from auth_sessions s
		where s.user_id = $1::uuid
		order by s.created_at desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Session, 0)
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// RevokeSession marks a session revoked (must belong to the caller).
func (db *DB) RevokeSession(ctx context.Context, sessionID, userID string) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `
		update auth_sessions
		set status = 'revoked', revoked_at = now()
		where id = $1::uuid and user_id = $2::uuid and status = 'active'`, sessionID, userID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteSession hard-deletes a session row (must belong to the caller). Used by
// logout so the session is removed from the device list instead of lingering as
// a revoked row; the same device reuses/recreates a single row on next login
// via its stable device_id.
func (db *DB) DeleteSession(ctx context.Context, sessionID, userID string) (bool, error) {
	tag, err := db.Pool.Exec(ctx,
		`delete from auth_sessions where id = $1::uuid and user_id = $2::uuid`, sessionID, userID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
