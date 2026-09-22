package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type LoginCode struct {
	ID        string
	Hash      string
	ExpiresAt time.Time
	Attempts  int
}

// InsertLoginCode persists a fresh one-time code.
func (db *DB) InsertLoginCode(ctx context.Context, destination, kind, hash string, ttl time.Duration) error {
	_, err := db.Pool.Exec(ctx, `
		insert into login_codes (destination, kind, code_hash, expires_at)
		values ($1, $2, $3, now() + $4::interval)`,
		destination, kind, hash, ttl.String())
	return err
}

// LatestLoginCode fetches the most recent unconsumed code for a destination.
func (db *DB) LatestLoginCode(ctx context.Context, destination, kind string) (*LoginCode, error) {
	var c LoginCode
	err := db.Pool.QueryRow(ctx, `
		select id::text, code_hash, expires_at, attempts
		from login_codes
		where destination = $1 and kind = $2 and consumed_at is null
		order by created_at desc
		limit 1`, destination, kind).Scan(&c.ID, &c.Hash, &c.ExpiresAt, &c.Attempts)
	if err == pgx.ErrNoRows {
		return nil, ErrNotFound
	}
	return &c, err
}

func (db *DB) IncrementLoginAttempts(ctx context.Context, id string) error {
	_, err := db.Pool.Exec(ctx, `update login_codes set attempts = attempts + 1 where id = $1::uuid`, id)
	return err
}

func (db *DB) ConsumeLoginCode(ctx context.Context, id string) error {
	_, err := db.Pool.Exec(ctx, `update login_codes set consumed_at = now() where id = $1::uuid`, id)
	return err
}

// CountRecentCodes reports how many codes were issued to a destination recently
// (used in addition to IP rate limits to throttle OTP spam).
func (db *DB) CountRecentCodes(ctx context.Context, destination string, since time.Duration) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx, `
		select count(*) from login_codes
		where destination = $1 and created_at > now() - $2::interval`,
		destination, since.String()).Scan(&n)
	return n, err
}
