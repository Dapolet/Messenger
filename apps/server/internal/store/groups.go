package store

// Group and broadcast-channel membership primitives.
//
// Every mutation here is a membership-row change, and every one of them keeps
// conversations.member_count in step inside the same transaction. That column is
// denormalized because COUNT(*) over a 200k-member group is not affordable on
// the chat-list path, so its correctness depends entirely on there being exactly
// one writer and that writer being in the same transaction. Incrementing rather
// than recounting is deliberate: a recount would be correct only if it could not
// interleave, and `member_count = member_count + n` is correct either way.
//
// Member-management mutations also take a row lock on the conversation first
// (see lockChat). The service layer's "the group must keep at least one owner"
// rule reads the owner count and then writes a role, and without serialization
// two concurrent demotions could each see two owners and each leave zero.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// CreateGroupParams describes a new group or broadcast channel.
type CreateGroupParams struct {
	// Kind is "group" or "channel". The conversations.kind check constraint is
	// the real gate; this is only for a friendlier error.
	Kind string
	// Title is required and is stored as given.
	Title string
	// Description is the group's about text; empty is fine.
	Description string
	// AvatarFileID is a files.id, or empty for none.
	AvatarFileID string
	// OwnerID becomes the sole 'owner' member. They are always a member.
	OwnerID string
	// MemberIDs are added as plain 'member' rows. Duplicates and ids that do not
	// exist are tolerated (the insert skips them), so the caller does not have
	// to pre-validate the whole list to keep a 50-person invite transactional.
	MemberIDs []string
}

// CreateGroup inserts the conversation, its owner row and the initial member
// rows, and returns the created chat.
//
// The owner is written first and the initial members as 'member', so a creator
// can never accidentally hand out admin rights at creation time; promotion is a
// separate, separately authorized act.
func (db *DB) CreateGroup(ctx context.Context, p CreateGroupParams) (*Chat, error) {
	created := &Chat{}
	err := db.WithTx(ctx, func(tx pgx.Tx) error {
		var avatar *string
		if p.AvatarFileID != "" {
			avatar = &p.AvatarFileID
		}
		if err := tx.QueryRow(ctx, `
			insert into conversations (kind, title, description, avatar_file_id, owner_id)
			values ($1, $2, $3, $4::uuid, $5::uuid)
			returning id::text`,
			p.Kind, p.Title, p.Description, avatar, p.OwnerID,
		).Scan(&created.ID); err != nil {
			return err
		}
		created.Kind = p.Kind
		created.Title = &p.Title
		created.Description = p.Description
		created.AvatarFileID = avatar
		created.OwnerID = p.OwnerID

		if _, err := tx.Exec(ctx, `
			insert into conversation_members (conversation_id, user_id, role)
			values ($1::uuid, $2::uuid, 'owner')`, created.ID, p.OwnerID); err != nil {
			return err
		}
		added, err := insertMembersTx(ctx, tx, created.ID, p.MemberIDs)
		if err != nil {
			return err
		}
		return setMemberCountTx(ctx, tx, created.ID, added+1)
	})
	if err != nil {
		return nil, err
	}
	// Re-read so the caller sees the row exactly as it was committed rather than
	// the partially populated struct above.
	return db.GetChat(ctx, created.ID)
}

// insertMembersTx adds member rows and returns how many were actually inserted.
// The count is derived from RowsAffected rather than from len(ids) so a list
// containing duplicates or unknown users cannot inflate member_count.
func insertMembersTx(ctx context.Context, tx pgx.Tx, chatID string, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
		insert into conversation_members (conversation_id, user_id)
		select $1::uuid, u::uuid from unnest($2::text[]) as u
		on conflict do nothing`, chatID, ids)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func setMemberCountTx(ctx context.Context, tx pgx.Tx, chatID string, n int) error {
	_, err := tx.Exec(ctx,
		`update conversations set member_count = $2 where id = $1::uuid`, chatID, n)
	return err
}

// lockChat takes a row lock on the conversation for the rest of the
// transaction, serializing member-management mutations against each other.
//
// It is the same lock the seq allocator takes, so a management write and a send
// cannot interleave destructively; the lock is held only for the length of one
// short management transaction, not for the duration of a send's fan-out.
func lockChat(ctx context.Context, tx pgx.Tx, chatID string) error {
	var kind string
	err := tx.QueryRow(ctx,
		`select kind from conversations where id = $1::uuid for update`, chatID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// AddMembers adds ids as plain members in the caller's transaction and returns
// how many were new.
//
// It is exported because three unrelated flows need to add a member inside a
// transaction they are already running: an ordinary invite, redeeming an open
// invite link, and approving a join request. Each of those must count the add and
// bump member_count atomically with whatever else it is doing — an invite link
// consumed without its member added, or a member added without the count moving,
// are both states the denormalized column cannot recover from on its own.
//
// The caller is responsible for any conversation row lock the surrounding
// operation needs; none is taken here because the callers that need one already
// hold it and the ones that do not are not making a rank decision.
func (db *DB) AddMembersTx(ctx context.Context, tx pgx.Tx, chatID string, ids []string) (int, error) {
	n, err := insertMembersTx(ctx, tx, chatID, ids)
	if err != nil || n == 0 {
		return n, err
	}
	_, err = tx.Exec(ctx,
		`update conversations set member_count = member_count + $2 where id = $1::uuid`, chatID, n)
	return n, err
}

// AddMembers adds ids as plain members and returns how many were new.
//
// Callers pass every candidate in one call so the permission check happens once
// and a partially-applied invite is impossible: either the whole batch lands or,
// if any id is unknown, the transaction rolls back.
func (db *DB) AddMembers(ctx context.Context, chatID string, ids []string) (int, error) {
	added := 0
	err := db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := lockChat(ctx, tx, chatID); err != nil {
			return err
		}
		if err := requireUsersExistTx(ctx, tx, ids); err != nil {
			return err
		}
		n, err := db.AddMembersTx(ctx, tx, chatID, ids)
		added = n
		return err
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

// requireUsersExistTx fails the transaction if any id is not a real user, so an
// invite naming a mistyped id is rejected whole instead of silently dropping
// that person from the batch.
func requireUsersExistTx(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx,
		`select id::text from users where id = any($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := 0
	for rows.Next() {
		found++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if found != len(dedupeStrings(ids)) {
		return fmt.Errorf("%w: one or more users do not exist", ErrNotFound)
	}
	return nil
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// RemoveMember removes one member and decrements member_count, reporting
// whether the row existed.
func (db *DB) RemoveMember(ctx context.Context, chatID, userID string) (bool, error) {
	removed := false
	err := db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := lockChat(ctx, tx, chatID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			delete from conversation_members
			where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		removed = true
		// The override row and any send-state row cascade from the member row.
		_, err = tx.Exec(ctx, `
			update conversations set member_count = greatest(member_count - 1, 0)
			where id = $1::uuid`, chatID)
		return err
	})
	if err != nil {
		return false, err
	}
	return removed, nil
}

// Member is one row of a group's member list, joined with enough of the user to
// render a row client-side without a second round trip per member.
type Member struct {
	UserID       string
	Role         string
	Username     string
	DisplayName  string
	AvatarFileID *string
	JoinedAt     time.Time
	// Grant and Revoke are the raw per-member override rows, not the effective
	// set. They come along because a member list that cannot show what somebody
	// actually holds is not enough to build the permission editor on: the
	// effective set is role defaults plus these, and re-deriving it here would
	// duplicate the rules. The caller resolves it with perms.EffectiveFromKeys.
	Grant  []string
	Revoke []string
}

// ListMembers returns a page of a group's members, ordered by rank then join
// time so the people who can actually administer the group are at the top.
//
// It is paginated rather than complete because a group is designed to reach
// 200k members; no caller may assume the result is the whole membership.
func (db *DB) ListMembers(ctx context.Context, chatID string, limit, offset int) ([]Member, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := db.Pool.Query(ctx, `
		select cm.user_id::text, cm.role, u.username::text, u.display_name,
		       u.avatar_file_id::text, cm.created_at,
		       coalesce(cmp.grant_perms, '{}'), coalesce(cmp.revoke_perms, '{}')
		from conversation_members cm
		join users u on u.id = cm.user_id
		-- Left join, because most members never deviate from their role and the
		-- override table holds a row only for the ones who do.
		left join conversation_member_permissions cmp
		       on cmp.conversation_id = cm.conversation_id and cmp.user_id = cm.user_id
		where cm.conversation_id = $1::uuid
		order by case cm.role when 'owner' then 0 when 'admin' then 1 else 2 end,
		         cm.created_at, cm.user_id
		limit $2 offset $3`, chatID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Member, 0, limit)
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.UserID, &m.Role, &m.Username, &m.DisplayName,
			&m.AvatarFileID, &m.JoinedAt, &m.Grant, &m.Revoke); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMemberRole changes one member's rank.
//
// The caller is responsible for the authorization and rank rules; this only
// persists the change under the conversation lock so a concurrent
// CountOwners-based guard sees a consistent state.
func (db *DB) SetMemberRole(ctx context.Context, chatID, userID, role string) error {
	return db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := lockChat(ctx, tx, chatID); err != nil {
			return err
		}
		return setMemberRoleTx(ctx, tx, chatID, userID, role)
	})
}

func setMemberRoleTx(ctx context.Context, tx pgx.Tx, chatID, userID, role string) error {
	tag, err := tx.Exec(ctx, `
		update conversation_members set role = $3
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID, role)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CountOwners returns how many members currently hold the owner role. The
// service uses it to refuse a change that would leave a group with no owner.
func (db *DB) CountOwners(ctx context.Context, chatID string) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx, `
		select count(*) from conversation_members
		where conversation_id = $1::uuid and role = 'owner'`, chatID).Scan(&n)
	return n, err
}

// TransferOwnership moves the owner role from one member to another as a single
// locked transaction, demoting the previous owner to admin.
//
// Both writes commit together on purpose. Promoting first would leave a window
// in which two members hold 'owner' and both pass the "am I the owner" checks;
// demoting first would leave a window in which nobody holds it and nobody can
// promote. Under the conversation lock a concurrent management write cannot
// interleave, so the group is never observed with zero or two owners.
func (db *DB) TransferOwnership(ctx context.Context, chatID, fromUserID, toUserID string) error {
	return db.WithTx(ctx, func(tx pgx.Tx) error {
		if err := lockChat(ctx, tx, chatID); err != nil {
			return err
		}
		var fromRole string
		err := tx.QueryRow(ctx, `
			select role from conversation_members
			where conversation_id = $1::uuid and user_id = $2::uuid
			for update`, chatID, fromUserID).Scan(&fromRole)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if fromRole != "owner" {
			return fmt.Errorf("%w: caller is not the owner", ErrNotFound)
		}
		tag, err := tx.Exec(ctx, `
			update conversation_members set role = 'owner'
			where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, toUserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: new owner is not a member", ErrNotFound)
		}
		_, err = tx.Exec(ctx, `
			update conversation_members set role = 'admin'
			where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, fromUserID)
		return err
	})
}

// GetMemberRole returns one member's rank, or ErrNotFound if they are not a
// member.
func (db *DB) GetMemberRole(ctx context.Context, chatID, userID string) (string, error) {
	var role string
	err := db.Pool.QueryRow(ctx, `
		select role from conversation_members
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return role, err
}

// MemberPerms is one member's stored overrides.
type MemberPerms struct {
	Grant  []string
	Revoke []string
}

// GetMemberPerms loads a member's overrides. A member with no override row is
// not an error: it is the overwhelmingly common case and means "exactly the
// role's defaults", reported as two empty slices.
func (db *DB) GetMemberPerms(ctx context.Context, chatID, userID string) (*MemberPerms, error) {
	out := &MemberPerms{Grant: []string{}, Revoke: []string{}}
	err := db.Pool.QueryRow(ctx, `
		select grant_perms, revoke_perms from conversation_member_permissions
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID).
		Scan(&out.Grant, &out.Revoke)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SetMemberPerms replaces a member's override row.
//
// grant and revoke must already be validated by the caller (perms.ParseKeys);
// this layer stores what it is given. Both empty is not representable — the
// table's check constraint forbids an all-empty row — so clearing every
// override deletes the row instead, which is also the state the vast majority of
// members are in.
func (db *DB) SetMemberPerms(ctx context.Context, chatID, userID string, grant, revoke []string) error {
	if len(grant) == 0 && len(revoke) == 0 {
		_, err := db.Pool.Exec(ctx, `
			delete from conversation_member_permissions
			where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, userID)
		return err
	}
	_, err := db.Pool.Exec(ctx, `
		insert into conversation_member_permissions
			(conversation_id, user_id, grant_perms, revoke_perms)
		values ($1::uuid, $2::uuid, $3::text[], $4::text[])
		on conflict (conversation_id, user_id)
		do update set grant_perms = $3::text[], revoke_perms = $4::text[],
		              updated_at = now()`,
		chatID, userID, grant, revoke)
	return err
}

// UpdateChatMeta writes the group attributes. A nil field is left unchanged, so
// a client can PATCH one attribute without resending the rest.
// UpdateChatMeta patches a chat's shared metadata.
//
// A nil argument means "leave this field alone" and an empty string means "clear
// it", which is why title and description coalesce while avatar_file_id is
// matched on emptiness: a client that PATCHes only the title must not silently
// wipe the group's avatar. Slow mode is nil-or-set (there is no separate "clear"
// to express, because 0 already is the absence of slow mode).
func (db *DB) UpdateChatMeta(ctx context.Context, chatID string, title, description, avatarFileID *string, slowModeSeconds *int) error {
	_, err := db.Pool.Exec(ctx, `
		update conversations set
			title = coalesce($2, title),
			description = coalesce($3, description),
			avatar_file_id = case
				when $4::text is null then avatar_file_id
				when $4::text = '' then null
				else $4::uuid end,
			slow_mode_seconds = coalesce($5, slow_mode_seconds)
		where id = $1::uuid`,
		chatID, title, description, avatarFileID, slowModeSeconds)
	return err
}
