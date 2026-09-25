package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

type Chat struct {
	ID            string
	Kind          string
	Title         *string
	OwnerID       string
	LastSeq       int64
	LastMessageAt time.Time
	CreatedAt     time.Time
}

// DirectChat is a 1:1 conversation plus its two members.
type DirectChat struct {
	ChatID  string
	MemberA string
	MemberB string
	Created bool
}

// canonicalPair orders two user ids so direct_chats.user_a < user_b holds.
func canonicalPair(a, b string) (string, string) {
	ca, cb := a, b
	if ca > cb {
		ca, cb = cb, ca
	}
	return ca, cb
}

// GetOrCreateDirect returns the 1:1 conversation between two users, creating
// it when needed. The direct_chats unique pair makes this race-safe under
// concurrent first-message attempts from both sides.
func (db *DB) GetOrCreateDirect(ctx context.Context, aID, bID string) (*Chat, bool, error) {
	ca, cb := canonicalPair(aID, bID)

	existing, err := db.directByPair(ctx, ca, cb)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}

	// Create path. Claim the pair key inside the same transaction; if a
	// concurrent creator wins the key we discard our conversation and adopt
	// the winner's id without claiming creation.
	created := &Chat{}
	claimed := false
	err = db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			insert into conversations (kind)
			values ('direct') returning id::text`,
		).Scan(&created.ID); err != nil {
			return err
		}
		created.Kind = "direct"
		for _, uid := range []string{aID, bID} {
			if _, err := tx.Exec(ctx, `
				insert into conversation_members (conversation_id, user_id)
				values ($1::uuid, $2::uuid)`, created.ID, uid); err != nil {
				return err
			}
		}
		res, err := tx.Exec(ctx, `
			insert into direct_chats (user_a, user_b, conversation_id)
			values ($1::uuid, $2::uuid, $3::uuid)
			on conflict do nothing`, ca, cb, created.ID)
		if err != nil {
			return err
		}
		claimed = res.RowsAffected() == 1
		if !claimed {
			// Lost the race: another transaction already created this pair.
			if _, err := tx.Exec(ctx,
				`delete from conversations where id = $1::uuid`, created.ID); err != nil {
				return err
			}
			return tx.QueryRow(ctx,
				`select conversation_id::text from direct_chats where user_a = $1::uuid and user_b = $2::uuid`,
				ca, cb).Scan(&created.ID)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return created, claimed, nil
}

func (db *DB) directByPair(ctx context.Context, ca, cb string) (*Chat, error) {
	c, err := scanChat(db.Pool.QueryRow(ctx, `
		select c.id::text, c.kind, coalesce(c.title, ''), coalesce(c.owner_id::text, ''), c.last_seq, c.last_message_at, c.created_at
		from direct_chats dc
		join conversations c on c.id = dc.conversation_id
		where dc.user_a = $1::uuid and dc.user_b = $2::uuid`, ca, cb))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// GetChat loads a conversation by id.
func (db *DB) GetChat(ctx context.Context, id string) (*Chat, error) {
	c, err := scanChat(db.Pool.QueryRow(ctx, `
		select id::text, kind, coalesce(title, ''), coalesce(owner_id::text, ''), last_seq, last_message_at, created_at
		from conversations where id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

func scanChat(row pgx.Row) (*Chat, error) {
	var c Chat
	var title string
	if err := row.Scan(&c.ID, &c.Kind, &title, &c.OwnerID, &c.LastSeq, &c.LastMessageAt, &c.CreatedAt); err != nil {
		return nil, err
	}
	c.Title = &title
	return &c, nil
}

type ChatListRow struct {
	ID               string
	Kind             string
	Title            *string
	LastSeq          int64
	LastMessageAt    time.Time
	LastReadSeq      int64
	LastDeliveredSeq int64
	IsPinned         bool
	IsArchived       bool
	MutedUntil       *time.Time

	LastMsgID          *string
	LastMsgSeq         *int64
	LastMsgSenderID    *string
	LastMsgClientMsgID *string
	LastMsgKind        *string
	LastMsgContent     []byte
	LastMsgCreatedAt   *time.Time
	LastMsgDeletedAt   *time.Time

	Draft          string
	DraftUpdatedAt *time.Time

	PeerID          *string
	PeerUsername    *string
	PeerDisplayName *string
	PeerBio         *string
	PeerAvatar      *string
}

const chatListQuery = `
	select
		c.id::text, c.kind, c.title, c.last_seq, c.last_message_at,
		cm.last_read_seq, cm.last_delivered_seq, cm.is_pinned, cm.is_archived, cm.muted_until,
		cm.draft, cm.draft_updated_at,
		l.id::text, l.seq, l.sender_id::text, l.client_message_id::text, l.kind, l.content, l.created_at, l.deleted_at,
		u.id::text, u.username::text, u.display_name, u.bio, u.avatar_file_id::text
	from conversation_members cm
	join conversations c on c.id = cm.conversation_id
	left join messages l on l.conversation_id = cm.conversation_id and l.seq = c.last_seq
	left join conversation_members pm on pm.conversation_id = cm.conversation_id and pm.user_id <> $1::uuid
	left join users u on u.id = pm.user_id
	where cm.user_id = $1::uuid`

func (db *DB) ListChats(ctx context.Context, userID string) ([]ChatListRow, error) {
	rows, err := db.Pool.Query(ctx, chatListQuery+`
		order by cm.is_pinned desc, c.last_message_at desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanChatListRows(rows)
}

func scanChatListRows(rows pgx.Rows) ([]ChatListRow, error) {
	out := make([]ChatListRow, 0)
	for rows.Next() {
		var r ChatListRow
		var lastID *string
		var lastSeq *int64
		var lastSenderID, lastKind *string
		var lastClientMsgID *string
		var lastContent []byte
		var lastCreatedAt, lastDeletedAt *time.Time
		err := rows.Scan(&r.ID, &r.Kind, &r.Title, &r.LastSeq, &r.LastMessageAt,
			&r.LastReadSeq, &r.LastDeliveredSeq, &r.IsPinned, &r.IsArchived, &r.MutedUntil,
			&r.Draft, &r.DraftUpdatedAt,
			&lastID, &lastSeq, &lastSenderID, &lastClientMsgID, &lastKind, &lastContent, &lastCreatedAt, &lastDeletedAt,
			&r.PeerID, &r.PeerUsername, &r.PeerDisplayName, &r.PeerBio, &r.PeerAvatar)
		if err != nil {
			return nil, err
		}
		r.LastMsgID, r.LastMsgSeq = lastID, lastSeq
		if lastSenderID != nil {
			r.LastMsgSenderID = lastSenderID
		}
		r.LastMsgClientMsgID = lastClientMsgID
		if lastKind != nil {
			r.LastMsgKind = lastKind
		}
		r.LastMsgContent = lastContent
		r.LastMsgCreatedAt = lastCreatedAt
		r.LastMsgDeletedAt = lastDeletedAt
		out = append(out, r)
	}
	return out, rows.Err()
}

// ChatIDsForUser loads the membership view used to gate fan-out delivery.
func (db *DB) ChatIDsForUser(ctx context.Context, userID string) (map[string]struct{}, error) {
	rows, err := db.Pool.Query(ctx,
		`select conversation_id::text from conversation_members where user_id = $1::uuid`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		set[id] = struct{}{}
	}
	return set, rows.Err()
}

func (db *DB) IsMember(ctx context.Context, userID, chatID string) (bool, error) {
	var ok bool
	err := db.Pool.QueryRow(ctx, `
		select exists (select 1 from conversation_members
			where conversation_id = $1::uuid and user_id = $2::uuid)`, chatID, userID).Scan(&ok)
	return ok, err
}

func (db *DB) PinChat(ctx context.Context, userID, chatID string, pinned bool) error {
	_, err := db.Pool.Exec(ctx, `
		update conversation_members set is_pinned = $3
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID, pinned)
	return err
}

func (db *DB) ArchiveChat(ctx context.Context, userID, chatID string, archived bool) error {
	_, err := db.Pool.Exec(ctx, `
		update conversation_members set is_archived = $3
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID, archived)
	return err
}

func (db *DB) MuteChat(ctx context.Context, userID, chatID string, until *time.Time) error {
	_, err := db.Pool.Exec(ctx, `
		update conversation_members set muted_until = $3
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID, until)
	return err
}

// DeleteConversation removes the conversation row; members, messages,
// reactions, pins, keys and poll votes are removed by on-delete cascade.
func (db *DB) DeleteConversation(ctx context.Context, chatID string) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `delete from conversations where id = $1::uuid`, chatID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// SetDraft stores the caller's draft for a conversation. Empty text clears it.
func (db *DB) SetDraft(ctx context.Context, userID, chatID, draft string) error {
	_, err := db.Pool.Exec(ctx, `
		update conversation_members
		set draft = $3, draft_updated_at = now()
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID, draft)
	return err
}

// SortedChatIDs returns member chats sorted by activity for sync gap checks.
func SortedChatIDs(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func errSQLState(err error) string {
	var pgErr interface{ Code() string }
	if errors.As(err, &pgErr) {
		return pgErr.Code()
	}
	return ""
}

func (db *DB) ConversationLastSeq(ctx context.Context, chatID string) (int64, error) {
	var seq int64
	err := db.Pool.QueryRow(ctx,
		`select last_seq from conversations where id = $1::uuid`, chatID).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return seq, err
}

func (db *DB) ConversationLastMessageAt(ctx context.Context, chatID string) (time.Time, error) {
	var t time.Time
	err := db.Pool.QueryRow(ctx,
		`select last_message_at from conversations where id = $1::uuid`, chatID).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	return t, err
}

var _ = fmt.Sprintf
