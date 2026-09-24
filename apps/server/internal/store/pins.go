package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pin is the pinned-message row for a conversation (at most one per chat).
type Pin struct {
	ConversationID string
	MessageID      string
	PinnedBy       string
	CreatedAt      time.Time
}

// PinnedMessage returns the conversation's pinned message, or ErrNotFound when
// nothing is pinned.
func (db *DB) PinnedMessage(ctx context.Context, chatID string) (*Pin, error) {
	p, err := scanPin(db.Pool.QueryRow(ctx, `
		select conversation_id::text, message_id::text, pinned_by::text, created_at
		from message_pins where conversation_id = $1::uuid`, chatID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// SetPin stores the pinned message for a conversation, replacing any previous
// pin (single-pin policy). The upsert returns the effective pin.
func (db *DB) SetPin(ctx context.Context, chatID, messageID, pinnedBy string) (*Pin, error) {
	return scanPin(db.Pool.QueryRow(ctx, `
		insert into message_pins (conversation_id, message_id, pinned_by)
		values ($1::uuid, $2::uuid, $3::uuid)
		on conflict (conversation_id) do update
		set message_id = excluded.message_id, pinned_by = excluded.pinned_by, created_at = now()
		returning conversation_id::text, message_id::text, pinned_by::text, created_at`,
		chatID, messageID, pinnedBy))
}

// ClearPin removes the conversation's pin.
func (db *DB) ClearPin(ctx context.Context, chatID string) error {
	_, err := db.Pool.Exec(ctx,
		`delete from message_pins where conversation_id = $1::uuid`, chatID)
	return err
}

// ClearPinIfMessage removes the pin when messageID is the current pin, and
// reports whether it was cleared. Used by "delete for everyone" to keep the
// single-pin invariant when the pinned message is tombstoned.
func (db *DB) ClearPinIfMessage(ctx context.Context, chatID, messageID string) (bool, error) {
	res, err := db.Pool.Exec(ctx, `
		delete from message_pins
		where conversation_id = $1::uuid and message_id = $2::uuid`, chatID, messageID)
	if err != nil {
		return false, err
	}
	return res.RowsAffected() > 0, nil
}

func scanPin(row pgx.Row) (*Pin, error) {
	var p Pin
	if err := row.Scan(&p.ConversationID, &p.MessageID, &p.PinnedBy, &p.CreatedAt); err != nil {
		return nil, err
	}
	return &p, nil
}
