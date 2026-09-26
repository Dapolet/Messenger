package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// MessageRow mirrors one row of the (partitioned) messages table.
type MessageRow struct {
	ID              string
	ConversationID  string
	Seq             int64
	SenderID        string
	ClientMessageID string
	Kind            string
	Content         []byte
	ReplyToSeq      *int64
	EditedAt        *time.Time
	DeletedAt       *time.Time
	CreatedAt       time.Time
	// ForwardedFrom is the jsonb ForwardRef of the source message when this row
	// is a forward, nil otherwise.
	ForwardedFrom []byte
	// ViewCount is the denormalized view total for a channel post. Always 0 in a
	// group, direct, or saved chat — views are a channel concept, and the counter
	// is maintained by the same statement that inserts the view row.
	ViewCount int
	// ThreadRootID names the post this message is a reply to, or nil for an
	// ordinary message. Only ever set in a channel: a reply is a message in the
	// channel's own stream that additionally says what it is answering, so it
	// inherits the channel's sequence, paging and fan-out unchanged.
	//
	// A reply's own ThreadRootID is never another reply, which is what keeps a
	// discussion exactly one level deep and makes this a plain equality lookup
	// rather than a recursive walk.
	ThreadRootID *string
}

const messageColumns = `m.conversation_id::text, m.id::text, m.seq, m.sender_id::text,
	m.client_message_id::text, m.kind, m.content, m.reply_to_seq, m.edited_at, m.deleted_at, m.created_at,
	m.forwarded_from, m.view_count, m.thread_root_id::text`

func scanMessageRow(row pgx.Row) (*MessageRow, error) {
	var m MessageRow
	err := row.Scan(&m.ConversationID, &m.ID, &m.Seq, &m.SenderID,
		&m.ClientMessageID, &m.Kind, &m.Content, &m.ReplyToSeq,
		&m.EditedAt, &m.DeletedAt, &m.CreatedAt, &m.ForwardedFrom, &m.ViewCount,
		&m.ThreadRootID)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// SearchMessages runs the per-chat full-text query against the message bodies
// and media captions (projected into search_tsv by migration 0006). tombstones
// ("delete for everyone") are excluded via deleted_at. Results are newest
// first, paginated backwards from beforeSeq, mirroring ListMessagesBefore so
// the caller can reuse the difference-style hydration and jump-to-message
// cursor. A blank query returns no rows.
func (db *DB) SearchMessages(ctx context.Context, chatID, query string, beforeSeq int64, limit int) ([]MessageRow, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := db.Pool.Query(ctx, `
		select `+messageColumns+`
		from messages m
		where m.conversation_id = $1::uuid
		  and m.deleted_at is null
		  and m.seq < $3
		  and m.search_tsv @@ websearch_to_tsquery('simple', $2)
		order by m.seq desc
		limit $4`, chatID, query, beforeSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectMessageRows(rows)
}

// SearchMessagesGlobal runs a full-text query across every conversation the
// requester belongs to (membership-gated), newest first. kind restricts the
// row kind to "text", "media" or "file" ("" = any), mirroring the column
// written by messages. beforeTS/beforeID form an opaque (created_at, id)
// cursor so results paginate backwards the same way chat search does. Results
// are rendered from the stored rows directly — no reaction/pin hydration, the
// search hit list only needs the excerpt, sender and conversation.
func (db *DB) SearchMessagesGlobal(ctx context.Context, requester, query, kind string, beforeTS int64, beforeID string, limit int) ([]MessageRow, error) {
	if strings.TrimSpace(query) == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	sql := `
		select ` + messageColumns + `
		from messages m
		join conversation_members cm on cm.conversation_id = m.conversation_id
		where cm.user_id = $1::uuid
		  and m.deleted_at is null
		  and m.search_tsv @@ websearch_to_tsquery('simple', $2)`
	args := []any{requester, query}
	if kind != "" {
		sql += ` and m.kind = $3`
		args = append(args, kind)
	}
	if beforeTS > 0 {
		if beforeID != "" {
			sql += ` and (m.created_at, m.id) < ($` + strconv.Itoa(len(args)+1) + `::timestamptz, $` + strconv.Itoa(len(args)+2) + `::uuid)`
			args = append(args, time.UnixMilli(beforeTS), beforeID)
		} else {
			sql += ` and m.created_at < $` + strconv.Itoa(len(args)+1) + `::timestamptz`
			args = append(args, time.UnixMilli(beforeTS))
		}
	}
	sql += `
		order by m.created_at desc, m.id desc
		limit ` + strconv.Itoa(limit)
	rows, err := db.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("global search: %w", err)
	}
	defer rows.Close()
	return collectMessageRows(rows)
}

// PreviewMessage returns a single message in a conversation by id. The caller
// must supply the conversation id so the query prunes to one partition.
func (db *DB) MessageByID(ctx context.Context, chatID, messageID string) (*MessageRow, error) {
	m, err := scanMessageRow(db.Pool.QueryRow(ctx, `
		select `+messageColumns+`
		from messages m
		where m.conversation_id = $1::uuid and m.id = $2::uuid`, chatID, messageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// InsertMessageTx allocates the next per-chat sequence number and inserts the
// message with an idempotent claim, all inside one transaction.
//
// The claim works because handlers always run while holding the conversation
// row lock (the same `select ... for update` that serializes seq allocation),
// so two concurrent sends from the same sender cannot both pass the key check.
//
// threadRootID is nil for an ordinary message and names the post being answered
// for a channel discussion reply. It rides the same insert as everything else
// rather than getting a follow-up update, so a reply is never briefly visible as
// a top-level channel post.
func (db *DB) InsertMessageTx(ctx context.Context, tx pgx.Tx,
	chatID, senderID, clientMsgID, kind string, content []byte, replyToSeq *int64, forwardedFrom []byte,
	threadRootID *string,
) (created bool, m *MessageRow, err error) {

	if _, err := tx.Exec(ctx,
		`select 1 from conversations where id = $1::uuid for update`, chatID); err != nil {
		return false, nil, err
	}

	// Idempotency claim. If the key already exists the whole send was
	// previously completed and we must return that message verbatim.
	res, err := tx.Exec(ctx, `
		insert into message_keys (sender_id, client_message_id, conversation_id, message_id, seq)
		values ($1::uuid, $2::uuid, $3::uuid, gen_random_uuid(), 0)
		on conflict (sender_id, client_message_id) do nothing`, senderID, clientMsgID, chatID)
	if err != nil {
		return false, nil, err
	}
	var msgID string
	if res.RowsAffected() == 0 {
		m, err := scanMessageRow(tx.QueryRow(ctx, `
			select `+messageColumns+`
			from messages m
			join message_keys k on k.conversation_id = m.conversation_id and k.message_id = m.id
			where k.sender_id = $1::uuid and k.client_message_id = $2::uuid`,
			senderID, clientMsgID))
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil, errors.New("store: idempotency key claimed but message missing")
		}
		return false, m, err
	}
	if err := tx.QueryRow(ctx, `
		select message_id::text from message_keys
		where sender_id = $1::uuid and client_message_id = $2::uuid`,
		senderID, clientMsgID).Scan(&msgID); err != nil {
		return false, nil, err
	}

	var seq int64
	if err := tx.QueryRow(ctx, `
		update conversations set last_seq = last_seq + 1
		where id = $1::uuid returning last_seq`, chatID).Scan(&seq); err != nil {
		return false, nil, err
	}

	if _, err := tx.Exec(ctx, `
		update message_keys set seq = $3
		where sender_id = $1::uuid and client_message_id = $2::uuid`,
		senderID, clientMsgID, seq); err != nil {
		return false, nil, err
	}

	m = &MessageRow{
		ConversationID:  chatID,
		Seq:             seq,
		SenderID:        senderID,
		ClientMessageID: clientMsgID,
		Kind:            kind,
		Content:         content,
		ReplyToSeq:      replyToSeq,
		ForwardedFrom:   forwardedFrom,
		ThreadRootID:    threadRootID,
	}
	err = tx.QueryRow(ctx, `
		insert into messages (id, conversation_id, seq, sender_id, client_message_id, kind, content, reply_to_seq, forwarded_from, thread_root_id)
		values ($1::uuid, $2::uuid, $3, $4::uuid, $5::uuid, $6, $7::jsonb, $8, $9::jsonb, $10::uuid)
		returning created_at`, msgID, chatID, seq, senderID, clientMsgID, kind, content, replyToSeq, forwardedFrom, threadRootID).
		Scan(&m.CreatedAt)
	if err != nil {
		return false, nil, err
	}
	m.ID = msgID

	if _, err := tx.Exec(ctx, `
		update conversations set last_message_id = $2::uuid, last_message_at = now()
		where id = $1::uuid`, chatID, m.ID); err != nil {
		return false, nil, err
	}
	return true, m, nil
}

// ListMessagesBefore paginates backwards from beforeSeq (exclusive), newest
// first. Used by GET .../messages and the infinite-scroll windowing.
func (db *DB) ListMessagesBefore(ctx context.Context, chatID string, beforeSeq int64, limit int) ([]MessageRow, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := db.Pool.Query(ctx, `
		select `+messageColumns+`
		from messages m
		where m.conversation_id = $1::uuid and m.seq < $2
		order by m.seq desc
		limit $3`, chatID, beforeSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectMessageRows(rows)
}

// ListMessagesAfter returns strictly-following messages ascending; used for
// reconnect difference sync.
func (db *DB) ListMessagesAfter(ctx context.Context, chatID string, afterSeq int64, limit int) ([]MessageRow, error) {
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := db.Pool.Query(ctx, `
		select `+messageColumns+`
		from messages m
		where m.conversation_id = $1::uuid and m.seq > $2
		order by m.seq asc
		limit $3`, chatID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return collectMessageRows(rows)
}

func collectMessageRows(rows pgx.Rows) ([]MessageRow, error) {
	out := make([]MessageRow, 0)
	for rows.Next() {
		m, err := scanMessageRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

// EditMessage rewrites content and stamps edited_at. Returns the updated row.
func (db *DB) EditMessage(ctx context.Context, chatID, messageID string, content []byte) (*MessageRow, error) {
	m, err := scanMessageRow(db.Pool.QueryRow(ctx, `
		update messages m set content = $3::jsonb, edited_at = now()
		where m.conversation_id = $1::uuid and m.id = $2::uuid
		returning `+messageColumns, chatID, messageID, content))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// SoftDeleteMessage tombstones a message ("delete for everyone").
func (db *DB) SoftDeleteMessage(ctx context.Context, chatID, messageID string) (*MessageRow, error) {
	m, err := scanMessageRow(db.Pool.QueryRow(ctx, `
		update messages m set deleted_at = now()
		where m.conversation_id = $1::uuid and m.id = $2::uuid and m.deleted_at is null
		returning `+messageColumns, chatID, messageID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

// MarkRead raises last_read_seq (bounded by the conversation watermark) and
// returns the resulting seq so the caller can broadcast a read receipt. The
// single UPDATE is atomic; no surrounding transaction is required.
func (db *DB) MarkRead(ctx context.Context, chatID, userID string, seq int64) (int64, error) {
	var effective int64
	err := db.Pool.QueryRow(ctx, `
		update conversation_members cm
		set last_read_seq = least($3, (select last_seq from conversations c where c.id = $1::uuid)),
			last_read_at = now()
		where cm.conversation_id = $1::uuid and cm.user_id = $2::uuid
			and cm.last_read_seq < least($3, (select last_seq from conversations c where c.id = $1::uuid))
		returning cm.last_read_seq`, chatID, userID, seq).Scan(&effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return seq, nil
	}
	return effective, err
}

// MarkDelivered raises last_delivered_seq (bounded like MarkRead).
func (db *DB) MarkDelivered(ctx context.Context, chatID, userID string, seq int64) (int64, error) {
	var effective int64
	err := db.Pool.QueryRow(ctx, `
		update conversation_members cm
		set last_delivered_seq = least($3, (select last_seq from conversations c where c.id = $1::uuid))
		where cm.conversation_id = $1::uuid and cm.user_id = $2::uuid
			and cm.last_delivered_seq < least($3, (select last_seq from conversations c where c.id = $1::uuid))
		returning cm.last_delivered_seq`, chatID, userID, seq).Scan(&effective)
	if errors.Is(err, pgx.ErrNoRows) {
		return seq, nil
	}
	return effective, err
}

// ReadState returns (delivered, read) seqs for a user in a chat.
func (db *DB) ReadState(ctx context.Context, chatID, userID string) (int64, int64, error) {
	var delivered, read int64
	err := db.Pool.QueryRow(ctx, `
		select last_delivered_seq, last_read_seq from conversation_members
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID).
		Scan(&delivered, &read)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, ErrNotFound
	}
	return delivered, read, err
}

// PeerReadState returns the highest (delivered, read) watermarks reached by any
// member other than excludeUserID. The client needs this to seed the per-message
// receipt ticks when a conversation is opened: without it every historical
// message would hydrate as "sent" until a *new* receipt happened to arrive over
// the socket, since the live path only ever raises the watermarks monotonically.
//
// max() over the other members gives "someone in this chat has read it", which
// is the right semantic for a direct chat (one peer) and for groups. A lone
// member (Saved Messages) or a chat with no one else yields 0,0 rather than an
// error: "nobody else has read anything" is the correct answer, not a failure.
//
// The aggregate always returns exactly one row, so there is no ErrNoRows case
// and no empty-set handling is needed.
func (db *DB) PeerReadState(ctx context.Context, chatID, excludeUserID string) (int64, int64, error) {
	var delivered, read int64
	err := db.Pool.QueryRow(ctx, `
		select coalesce(max(last_delivered_seq), 0), coalesce(max(last_read_seq), 0)
		from conversation_members
		where conversation_id = $1::uuid and user_id <> $2::uuid`, chatID, excludeUserID).
		Scan(&delivered, &read)
	return delivered, read, err
}
