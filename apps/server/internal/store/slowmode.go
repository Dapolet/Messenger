package store

// Slow-mode enforcement.
//
// Slow mode is the one chat setting that has to be decided *inside* the same
// transaction as the write it gates, because a check that happens before the
// transaction and a write that happens inside it can be interleaved: two
// messages sent back to back would both read an empty chat_send_state and both
// be accepted, which is the exact thing slow mode exists to prevent.
//
// The conversation row lock that InsertMessageTx already takes is what makes this
// safe — it is taken first, and both of these run after it, so sends into one
// chat are strictly serialized. The cost is that a send into a slow-mode chat
// waits behind any other send into that same chat, which is bounded by a single
// row insert and is not a concern at the rates a chat actually receives messages.
//
// The cost of the common case is one indexed lookup that is skipped entirely
// when slow_mode_seconds is 0, which is almost always.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// SlowModeState is the factual answer to "may this user post right now", with no
// policy attached. The service layer decides what to do about it; keeping the
// decision out of here is what lets the same query serve both the send path and
// a "when may I post next" hint.
type SlowModeState struct {
	// Blocked is true when the caller must wait.
	Blocked bool
	// RetryAfter is how long remains. Zero when not blocked.
	RetryAfter time.Duration
	// Interval is the chat's configured spacing, for a client that wants to
	// show it. Zero when the chat has no slow mode.
	Interval time.Duration
}

// CheckSlowModeTx reports whether a member is inside their slow-mode window.
//
// It takes the conversation row lock itself, as its first statement, and must be
// the first call in the send transaction. InsertMessageTx takes the same lock a
// moment later, which is then a no-op re-lock of a row this transaction already
// holds — so sends into one chat are serialized, and the check cannot observe a
// chat_send_state that a concurrent send is in the middle of writing.
//
// An exempt sender short-circuits before any statement at all, so the moderator
// exemption costs nothing.
func (db *DB) CheckSlowModeTx(ctx context.Context, tx pgx.Tx, chatID, userID, clientMsgID string, exempt bool, now time.Time) (SlowModeState, error) {
	if exempt {
		return SlowModeState{}, nil
	}
	var intervalSeconds int
	if err := tx.QueryRow(ctx,
		`select slow_mode_seconds from conversations where id = $1::uuid for update`, chatID).
		Scan(&intervalSeconds); err != nil {
		return SlowModeState{}, err
	}
	if intervalSeconds <= 0 {
		return SlowModeState{}, nil
	}
	interval := time.Duration(intervalSeconds) * time.Second

	// An idempotent retry of an already-accepted message is not a new post, so it
	// must not be throttled: otherwise the client would be told its retry failed
	// for a message that is genuinely in the chat.
	if clientMsgID != "" {
		var claimed bool
		if err := tx.QueryRow(ctx, `
			select exists (select 1 from message_keys
				where sender_id = $1::uuid and client_message_id = $2::uuid)`,
			userID, clientMsgID).Scan(&claimed); err != nil {
			return SlowModeState{}, err
		}
		if claimed {
			return SlowModeState{Interval: interval}, nil
		}
	}

	var lastSent *time.Time
	if err := tx.QueryRow(ctx, `
		select last_sent_at from chat_send_state
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID).
		Scan(&lastSent); err != nil && !isNoRows(err) {
		return SlowModeState{}, err
	}
	if lastSent == nil {
		return SlowModeState{Interval: interval}, nil
	}
	elapsed := now.Sub(*lastSent)
	if elapsed < interval {
		return SlowModeState{Blocked: true, RetryAfter: interval - elapsed, Interval: interval}, nil
	}
	return SlowModeState{Interval: interval}, nil
}

// RecordSendTx stamps a member's last successful send.
//
// It is called only when a message was actually created, so an idempotent retry
// does not extend the sender's window, and it is the last statement in the
// transaction so a rollback anywhere above also discards the stamp.
func (db *DB) RecordSendTx(ctx context.Context, tx pgx.Tx, chatID, userID string, now time.Time) error {
	_, err := tx.Exec(ctx, `
		insert into chat_send_state (conversation_id, user_id, last_sent_at)
		values ($1::uuid, $2::uuid, $3)
		on conflict (conversation_id, user_id)
		do update set last_sent_at = excluded.last_sent_at`, chatID, userID, now)
	return err
}

// LastSentAt reports a member's last successful send, for a client that wants to
// schedule an enabled composer. Returns nil when they have never posted.
func (db *DB) LastSentAt(ctx context.Context, chatID, userID string) (*time.Time, error) {
	var t *time.Time
	err := db.Pool.QueryRow(ctx, `
		select last_sent_at from chat_send_state
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID).Scan(&t)
	if err != nil && !isNoRows(err) {
		return nil, err
	}
	return t, nil
}

func isNoRows(err error) bool {
	return errors.Is(err, pgx.ErrNoRows)
}
