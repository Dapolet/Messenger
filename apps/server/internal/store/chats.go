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

	// Group/channel attributes, added by migration 0016. They are meaningful
	// for every kind (a direct chat has a member_count of 2 and an empty
	// description) because reading them costs nothing and a caller should not
	// have to branch on kind to know which fields are safe to read.
	Description     string
	AvatarFileID    *string
	MemberCount     int
	SlowModeSeconds int

	// DiscussionsEnabled is a channel-only switch added by migration 0017, and
	// reads true for every other kind for the same reason the fields above do: a
	// caller should not have to branch on kind to know which fields are safe to
	// read, and a direct chat has no discussion surface to report as off.
	DiscussionsEnabled bool
}

// scanChat is the single reader for conversations rows. Every query that
// produces a Chat must select exactly these columns in this order; keeping one
// reader is what stops the group attributes from quietly going missing on one
// of the direct/saved/group lookups.
//
// The columns are qualified with the alias c because two of the three lookups
// join another table that also has a created_at (saved_chats), and an
// unqualified list would make the name ambiguous in exactly those queries.
const chatColumns = `c.id::text, c.kind, coalesce(c.title, ''), coalesce(c.owner_id::text, ''),
	c.last_seq, c.last_message_at, c.created_at,
	coalesce(c.description, ''), c.avatar_file_id::text, c.member_count, c.slow_mode_seconds,
	c.discussions_enabled`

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
		// member_count is denormalized (migration 0016) and is maintained in
		// the same transaction as the membership rows it reflects, so it is
		// correct for direct chats too and not only for groups.
		if _, err := tx.Exec(ctx, `
			update conversations set member_count = 2 where id = $1::uuid`, created.ID); err != nil {
			return err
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
		select `+chatColumns+`
		from direct_chats dc
		join conversations c on c.id = dc.conversation_id
		where dc.user_a = $1::uuid and dc.user_b = $2::uuid`, ca, cb))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// SavedTitle is the fallback title stored on a saved conversation. Clients
// localize the name, so this only needs to be stable and recognizable.
const SavedTitle = "Saved Messages"

// GetOrCreateSaved returns the caller's Saved Messages conversation, creating
// it when needed. saved_chats keys on user_id, so a user can only ever have one;
// the get-or-create is race-safe under concurrent calls (e.g. several devices
// syncing at once): the loser of the insert claims nothing, deletes the
// conversation it speculatively created and adopts the winner's id.
func (db *DB) GetOrCreateSaved(ctx context.Context, userID string) (*Chat, bool, error) {
	existing, err := db.savedByUser(ctx, userID)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}

	created := &Chat{}
	claimed := false
	err = db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			insert into conversations (kind, title, owner_id)
			values ('saved', $2, $1::uuid) returning id::text`,
			userID, SavedTitle,
		).Scan(&created.ID); err != nil {
			return err
		}
		created.Kind = "saved"
		title := SavedTitle
		created.Title = &title
		created.OwnerID = userID
		// The owner is also the only member, and it is pinned so Saved Messages
		// sorts to the very top of the chat list.
		if _, err := tx.Exec(ctx, `
			insert into conversation_members (conversation_id, user_id, role, is_pinned)
			values ($1::uuid, $2::uuid, 'owner', true)`, created.ID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update conversations set member_count = 1 where id = $1::uuid`, created.ID); err != nil {
			return err
		}
		res, err := tx.Exec(ctx, `
			insert into saved_chats (user_id, conversation_id)
			values ($1::uuid, $2::uuid)
			on conflict do nothing`, userID, created.ID)
		if err != nil {
			return err
		}
		claimed = res.RowsAffected() == 1
		if !claimed {
			// Lost the race: another transaction already created this user's
			// saved chat, so drop ours and point at the winner.
			if _, err := tx.Exec(ctx,
				`delete from conversations where id = $1::uuid`, created.ID); err != nil {
				return err
			}
			return tx.QueryRow(ctx,
				`select conversation_id::text from saved_chats where user_id = $1::uuid`,
				userID).Scan(&created.ID)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return created, claimed, nil
}

func (db *DB) savedByUser(ctx context.Context, userID string) (*Chat, error) {
	c, err := scanChat(db.Pool.QueryRow(ctx, `
		select `+chatColumns+`
		from saved_chats sc
		join conversations c on c.id = sc.conversation_id
		where sc.user_id = $1::uuid`, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// GetChat loads a conversation by id.
func (db *DB) GetChat(ctx context.Context, id string) (*Chat, error) {
	c, err := scanChat(db.Pool.QueryRow(ctx, `
		select `+chatColumns+`
		from conversations c where c.id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

func scanChat(row pgx.Row) (*Chat, error) {
	var c Chat
	var title string
	if err := row.Scan(&c.ID, &c.Kind, &title, &c.OwnerID, &c.LastSeq, &c.LastMessageAt, &c.CreatedAt,
		&c.Description, &c.AvatarFileID, &c.MemberCount, &c.SlowModeSeconds, &c.DiscussionsEnabled); err != nil {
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

// chatListQuery resolves each caller's chat list.
//
// The peer columns describe the *other* participant and are only meaningful
// for kind='direct', but the lookup is expressed as a LEFT JOIN LATERAL with
// LIMIT 1 rather than a plain join: a plain `... and pm.user_id <> $1` would
// return one row per non-self member, so a 200k-member group would multiply
// into 199,999 rows for a single chat. The LATERAL form is driven by the
// conversation_members primary key, so the planner can stop at the first
// matching row and a group's cost stays at one index probe regardless of size.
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
	left join lateral (
		select pm.user_id
		from conversation_members pm
		where pm.conversation_id = c.id and pm.user_id <> $1::uuid
		limit 1
	) peer on true
	left join users u on u.id = peer.user_id
	where cm.user_id = $1::uuid`

func (db *DB) ListChats(ctx context.Context, userID string) ([]ChatListRow, error) {
	// Saved Messages always outranks everything else so it stays at the very top
	// of the list, then user pins, then recency.
	rows, err := db.Pool.Query(ctx, chatListQuery+`
		order by (c.kind = 'saved') desc, cm.is_pinned desc, c.last_message_at desc`, userID)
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
