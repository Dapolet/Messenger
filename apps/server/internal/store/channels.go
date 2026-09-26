package store

// Channel views and discussion replies.
//
// Both are deliberately thin, because both underlying facts already live
// somewhere else and a second copy of either is a thing that can be wrong. A
// view is a row in message_views; a reply is a message in the channel's own
// stream carrying the id of the post it answers in thread_root_id.
//
// The one number that *is* denormalized is messages.view_count, because a post
// list reads it per row and a correlated COUNT over message_views per row would
// be a per-post scan. It is written in the same statement as the view row, so
// there is no window in which the two disagree and no job to reconcile them.
//
// Reply counts are deliberately NOT denormalized, for the same reason views
// originally were not. A discussion is not a separate conversation with its own
// row to hang a counter off; it is a set of messages in the channel, and a
// counter would be a second copy of "how many of these rows exist". The count is
// a correlated count at read time against the partial index, which costs one
// index-only probe per post on a page of posts and removes an entire class of
// drift bug.
//
// Nothing here creates a conversation, and that is the whole shape of the
// change: a reply is a channel message, so it inherits sequence allocation,
// keyset paging, realtime fan-out and moderation with no special cases.

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RecordViewTx notes that userID has seen a channel post, and returns true when
// this was a first view (so the caller knows the total moved).
//
// Dedup is the primary key on (message_id, user_id), enforced by the insert
// itself rather than by a prior SELECT. A client that retries its view beacon —
// on reconnect, on a flaky link, because the user swiped past the same post
// twice — cannot inflate the counter, and two concurrent beacons from different
// devices do not need to coordinate.
func (db *DB) RecordViewTx(ctx context.Context, tx pgx.Tx, chatID, messageID, userID string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into message_views (conversation_id, message_id, user_id)
		values ($1::uuid, $2::uuid, $3::uuid)
		on conflict do nothing`, chatID, messageID, userID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		// Already counted. Returning false without touching view_count is the
		// whole point: a repeat view is not a new view.
		return false, nil
	}
	if _, err := tx.Exec(ctx,
		`update messages set view_count = view_count + 1
		 where conversation_id = $1::uuid and id = $2::uuid`, chatID, messageID); err != nil {
		return false, err
	}
	return true, nil
}

// ViewCount is the denormalized total, for callers that want the number alone.
func (db *DB) ViewCount(ctx context.Context, chatID, messageID string) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx,
		`select view_count from messages where conversation_id = $1::uuid and id = $2::uuid`,
		chatID, messageID).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return n, err
}

// HasViewed reports whether userID is already counted among a post's viewers.
//
// This exists only to let a client skip re-sending a beacon it has nothing new
// to say about. It is not an authorization input.
func (db *DB) HasViewed(ctx context.Context, messageID, userID string) (bool, error) {
	var one int
	err := db.Pool.QueryRow(ctx,
		`select 1 from message_views where message_id = $1::uuid and user_id = $2::uuid`,
		messageID, userID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ---- discussions -----------------------------------------------------------------------

// Querier is the read side shared by a pool and a transaction, so a helper can
// be used either standalone or inside a caller's transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// replyCountColumns is the live-reply count for a post, written so it can be
// selected either correlated against one post or as a lateral against a page of
// them.
//
// Tombstones are excluded because a deleted reply is not part of what anyone
// reads; a discussion whose replies are all deleted reads as empty, which is the
// same answer it gave before replies moved into the channel.
const replyCountColumns = `(select count(*) from messages r
	where r.conversation_id = m.conversation_id
	  and r.thread_root_id = m.id
	  and r.deleted_at is null)`

// ReplyCount returns how many live replies a post has.
func (db *DB) ReplyCount(ctx context.Context, chatID, postMessageID string) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx, `
		select `+replyCountColumns+`
		from messages m
		where m.conversation_id = $1::uuid and m.id = $2::uuid`, chatID, postMessageID).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return n, err
}

// AttachReplyCounts fills in the reply count for each post on a page.
//
// One query for the whole page rather than one per post, because a channel page
// is read on every scroll settle and an N+1 there is the difference between a
// smooth feed and a stuttering one. Posts nobody has replied to are simply absent
// from the map, which the caller reads the same way it read a thread-less post
// before: no entry means a count of zero.
func AttachReplyCounts(ctx context.Context, q Querier, chatID string, ids []string) (map[string]int, error) {
	out := map[string]int{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		select m.id::text, `+replyCountColumns+`
		from unnest($1::uuid[]) with ordinality as u(id, ord)
		join messages m on m.conversation_id = $2::uuid and m.id = u.id
		where exists (
			select 1 from messages r
			where r.conversation_id = m.conversation_id
			  and r.thread_root_id = m.id
			  and r.deleted_at is null)
		order by u.ord`, ids, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var postID string
		var n int
		if err := rows.Scan(&postID, &n); err != nil {
			return nil, err
		}
		out[postID] = n
	}
	return out, rows.Err()
}

// ListReplies pages a post's replies oldest-first, which is the direction a
// discussion is read in.
//
// beforeSeq is exclusive and nil/0 means "from the beginning"; a client walking
// backwards through history passes the oldest seq it has. Paging is keyset on
// seq like every other message read in this codebase, so a reply arriving
// mid-scroll cannot shift the window the way an offset would.
//
// Tombstones are excluded, which is what keeps this list consistent with
// ReplyCount: a discussion whose replies are all deleted counts 0 and shows
// nothing, rather than counting 0 while still rendering a row per deleted reply.
//
// The post itself is not included. The client already has it — it is rendering
// the reply list underneath it — and re-sending it would let the two copies drift
// apart.
func (db *DB) ListReplies(ctx context.Context, chatID, postMessageID string, beforeSeq int64, limit int) ([]MessageRow, error) {
	rows, err := db.Pool.Query(ctx, `
		select `+messageColumns+`
		from messages m
		where m.conversation_id = $1::uuid
		  and m.thread_root_id = $2::uuid
		  and m.deleted_at is null
		  and m.seq < $3
		order by m.seq desc
		limit $4`, chatID, postMessageID, beforeSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectMessageRows(rows)
}

// ListRepliesAfter pages replies newer than afterSeq, oldest first. This is the
// catch-up direction: a client that has a discussion open and receives a live
// envelope for a reply asks for everything it missed rather than refetching.
func (db *DB) ListRepliesAfter(ctx context.Context, chatID, postMessageID string, afterSeq int64, limit int) ([]MessageRow, error) {
	rows, err := db.Pool.Query(ctx, `
		select `+messageColumns+`
		from messages m
		where m.conversation_id = $1::uuid
		  and m.thread_root_id = $2::uuid
		  and m.deleted_at is null
		  and m.seq > $3
		order by m.seq
		limit $4`, chatID, postMessageID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectMessageRows(rows)
}

// DiscussionsEnabled reports whether a channel accepts new replies. Absent from
// the row (a group, a direct chat, a saved chat) it is true, because those kinds
// have no discussion surface for it to switch off.
func (db *DB) DiscussionsEnabled(ctx context.Context, q Querier, chatID string) (bool, error) {
	var enabled bool
	err := q.QueryRow(ctx,
		`select discussions_enabled from conversations where id = $1::uuid`, chatID).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return enabled, err
}

// SetDiscussionsEnabledQ is SetDiscussionsEnabled inside a caller's transaction.
func (db *DB) SetDiscussionsEnabledQ(ctx context.Context, q Querier, chatID string, enabled bool) error {
	tag, err := q.Exec(ctx,
		`update conversations set discussions_enabled = $2 where id = $1::uuid`, chatID, enabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetDiscussionsEnabled turns a channel's discussion surface on or off.
//
// Switching it off is not a delete: existing replies stay and stay readable, so
// an admin who turns discussions off to quiet a channel does not destroy what
// people already wrote, and turning it back on restores the surface with its
// history intact. Only the affordance and new replies are affected.
func (db *DB) SetDiscussionsEnabled(ctx context.Context, chatID string, enabled bool) error {
	return db.SetDiscussionsEnabledQ(ctx, db.Pool, chatID, enabled)
}
