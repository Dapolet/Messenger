package store

// Invite links and join requests.
//
// The two are one feature seen from two sides: an invite link is an offer, and a
// join request is what happens when the chat is set to require approval and
// somebody takes the offer anyway. Approving a request consumes the link, so a
// link with max_uses = 1 admits exactly one person no matter which door they
// came through.
//
// Tokens are never stored. The service generates 32 bytes of crypto/rand,
// base64url-encodes them, and persists only sha256(token). Redemption looks the
// link up *by hash* through the unique index on token_hash, so there is no
// byte-by-byte comparison anywhere — an indexed equality on a 256-bit digest is
// strictly stronger than the constant-time compare the migration comment
// describes, because there is no comparison to time and no token to leak through
// a partial match.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrLinkDead is returned when a link cannot be redeemed: revoked, expired, or
// exhausted. The three are deliberately indistinguishable to the caller — a
// redeem endpoint that says "expired" versus "revoked" is an oracle for probing
// which links a group once issued.
var ErrLinkDead = errors.New("store: invite link is no longer usable")

const uniqueViolation = "23505"

type InviteLink struct {
	ID               string
	ConversationID   string
	CreatedBy        string
	Label            string
	RequiresApproval bool
	MaxUses          *int
	UseCount         int
	ExpiresAt        *time.Time
	RevokedAt        *time.Time
	CreatedAt        time.Time
}

// CreateInviteParams describes a new link.
type CreateInviteParams struct {
	ConversationID   string
	CreatedBy        string
	TokenHash        []byte
	Label            string
	RequiresApproval bool
	MaxUses          *int
	ExpiresAt        *time.Time
}

const inviteColumns = `id::text, conversation_id::text, created_by::text, label,
	requires_approval, max_uses, use_count, expires_at, revoked_at, created_at`

func (db *DB) CreateInviteLink(ctx context.Context, p CreateInviteParams) (*InviteLink, error) {
	var l InviteLink
	err := db.Pool.QueryRow(ctx, `
		insert into invite_links
			(conversation_id, created_by, token_hash, label, requires_approval, max_uses, expires_at)
		values ($1::uuid, $2::uuid, $3, $4, $5, $6, $7)
		returning `+inviteColumns,
		p.ConversationID, p.CreatedBy, p.TokenHash, p.Label, p.RequiresApproval, p.MaxUses, p.ExpiresAt,
	).Scan(&l.ID, &l.ConversationID, &l.CreatedBy, &l.Label,
		&l.RequiresApproval, &l.MaxUses, &l.UseCount, &l.ExpiresAt, &l.RevokedAt, &l.CreatedAt)
	return &l, err
}

// ListLiveInviteLinks returns the links still redeemable, newest first. The
// partial index on (conversation_id, created_at desc) where revoked_at is null
// makes this proportional to live links rather than to all links ever issued.
func (db *DB) ListLiveInviteLinks(ctx context.Context, chatID string) ([]InviteLink, error) {
	rows, err := db.Pool.Query(ctx, `
		select `+inviteColumns+` from invite_links
		where conversation_id = $1::uuid and revoked_at is null
		order by created_at desc`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InviteLink{}
	for rows.Next() {
		var l InviteLink
		if err := rows.Scan(&l.ID, &l.ConversationID, &l.CreatedBy, &l.Label,
			&l.RequiresApproval, &l.MaxUses, &l.UseCount, &l.ExpiresAt, &l.RevokedAt, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// RevokeInviteLink soft-deletes a link, reporting whether it was live.
func (db *DB) RevokeInviteLink(ctx context.Context, chatID, linkID string) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `
		update invite_links set revoked_at = now()
		where id = $1::uuid and conversation_id = $2::uuid and revoked_at is null`, linkID, chatID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// inviteLive is the single definition of "this link can still be redeemed".
//
// Both the lookup and the claim filter on it, and they are written to share this
// one constant because the two must agree exactly. If the lookup considered an
// exhausted link live while the claim considered it dead, an approval-gated link
// would keep accepting applications after its last use was gone, and approving
// those applications would hand out membership the max_uses was meant to withhold.
const inviteLive = `revoked_at is null
	and (expires_at is null or expires_at > now())
	and (max_uses is null or use_count < max_uses)`

// InviteLinkByTokenHash resolves a presented token to a link that is still
// redeemable. A miss is ErrLinkDead, not ErrNotFound, so the service has one
// error to report for every unusable link: revoked, expired, exhausted, and
// never-existed are the same answer, which is what stops the endpoint being used
// to probe which links a group has issued or which are still live.
func (db *DB) InviteLinkByTokenHash(ctx context.Context, tokenHash []byte) (*InviteLink, error) {
	var l InviteLink
	err := db.Pool.QueryRow(ctx, `
		select `+inviteColumns+` from invite_links
		where token_hash = $1 and `+inviteLive, tokenHash).
		Scan(&l.ID, &l.ConversationID, &l.CreatedBy, &l.Label,
			&l.RequiresApproval, &l.MaxUses, &l.UseCount, &l.ExpiresAt, &l.RevokedAt, &l.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLinkDead
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// ConsumeInviteLinkTx claims one use of a link, atomically.
//
// Validity is part of the WHERE clause rather than a check the caller made
// earlier, so a link that expires, is revoked, or runs out between the lookup and
// the claim cannot be redeemed: the update simply matches no row. This is the
// only place a use is counted, which is what makes max_uses trustworthy.
func (db *DB) ConsumeInviteLinkTx(ctx context.Context, tx pgx.Tx, linkID string) error {
	tag, err := tx.Exec(ctx, `
		update invite_links set use_count = use_count + 1
		where id = $1::uuid and `+inviteLive, linkID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrLinkDead
	}
	return nil
}

// ---- join requests ------------------------------------------------------------------

// JoinRequest is one application to join an approval-gated chat.
type JoinRequest struct {
	ID             string
	ConversationID string
	UserID         string
	InviteLinkID   *string
	Note           string
	Status         string
	DecidedBy      *string
	DecidedAt      *time.Time
	CreatedAt      time.Time
	// Applicant identity, joined in so the queue renders without N+1 lookups.
	Username     string
	DisplayName  string
	AvatarFileID *string
}

// Join request statuses, mirroring the table's check constraint.
const (
	JoinPending  = "pending"
	JoinApproved = "approved"
	JoinRejected = "rejected"
)

const joinColumns = `j.id::text, j.conversation_id::text, j.user_id::text, j.invite_link_id::text,
	j.note, j.status, j.decided_by::text, j.decided_at, j.created_at,
	u.username::text, u.display_name, u.avatar_file_id::text`

// CreateJoinRequest records an application, returning created=false when the
// user already has a pending one.
//
// Re-applying after a rejection reopens the existing decided row rather than
// inserting a second one, so a user cannot accumulate a history of spam
// applications and an admin's queue stays one row per person. A pending request
// is left exactly as it is, which makes applying idempotent for a client that
// retries.
func (db *DB) CreateJoinRequest(ctx context.Context, chatID, userID string, linkID *string, note string) (*JoinRequest, bool, error) {
	var id string
	err := db.Pool.QueryRow(ctx, `
		insert into join_requests (conversation_id, user_id, invite_link_id, note)
		values ($1::uuid, $2::uuid, $3::uuid, $4)
		returning id::text`, chatID, userID, linkID, note).Scan(&id)
	if err == nil {
		req, err := db.JoinRequestByID(ctx, id)
		return req, true, err
	}
	// A unique violation on the pending index means this user is already in the
	// queue, or was before and has just been decided by an admin in a racing
	// request. Any other violation is a real error.
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != uniqueViolation ||
		pgErr.ConstraintName != "join_requests_pending_uniq" {
		return nil, false, err
	}
	err = db.Pool.QueryRow(ctx, `
		update join_requests
		set status = 'pending', note = $3, invite_link_id = $4,
		    decided_by = null, decided_at = null, created_at = now()
		where conversation_id = $1::uuid and user_id = $2::uuid and status <> 'pending'
		returning id::text`, chatID, userID, note, linkID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// Still pending: the idempotent case.
		req, ferr := db.pendingJoinRequest(ctx, chatID, userID)
		return req, false, ferr
	}
	if err != nil {
		return nil, false, err
	}
	req, err := db.JoinRequestByID(ctx, id)
	return req, true, err
}

func (db *DB) JoinRequestByID(ctx context.Context, id string) (*JoinRequest, error) {
	return db.scanJoinRequest(db.Pool.QueryRow(ctx,
		`select `+joinColumns+` from join_requests j
		 join users u on u.id = j.user_id where j.id = $1::uuid`, id))
}

func (db *DB) pendingJoinRequest(ctx context.Context, chatID, userID string) (*JoinRequest, error) {
	return db.scanJoinRequest(db.Pool.QueryRow(ctx,
		`select `+joinColumns+` from join_requests j
		 join users u on u.id = j.user_id
		 where j.conversation_id = $1::uuid and j.user_id = $2::uuid and j.status = 'pending'`,
		chatID, userID))
}

// ListPendingJoinRequests returns the approval queue. The partial index on
// (conversation_id, created_at desc) where status = 'pending' keeps this
// proportional to the queue rather than to the chat's full application history,
// which is why history is kept at all.
func (db *DB) ListPendingJoinRequests(ctx context.Context, chatID string, limit, offset int) ([]JoinRequest, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := db.Pool.Query(ctx, `
		select `+joinColumns+` from join_requests j
		join users u on u.id = j.user_id
		where j.conversation_id = $1::uuid and j.status = 'pending'
		order by j.created_at
		limit $2 offset $3`, chatID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JoinRequest{}
	for rows.Next() {
		var r JoinRequest
		if err := rows.Scan(&r.ID, &r.ConversationID, &r.UserID, &r.InviteLinkID,
			&r.Note, &r.Status, &r.DecidedBy, &r.DecidedAt, &r.CreatedAt,
			&r.Username, &r.DisplayName, &r.AvatarFileID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (db *DB) scanJoinRequest(row pgx.Row) (*JoinRequest, error) {
	var r JoinRequest
	err := row.Scan(&r.ID, &r.ConversationID, &r.UserID, &r.InviteLinkID,
		&r.Note, &r.Status, &r.DecidedBy, &r.DecidedAt, &r.CreatedAt,
		&r.Username, &r.DisplayName, &r.AvatarFileID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ResolveJoinRequestTx records a decision. The status guard means a request that
// was already decided cannot be decided again, so two admins clicking approve at
// the same moment produce one approval and one no-op rather than two approvals.
func (db *DB) ResolveJoinRequestTx(ctx context.Context, tx pgx.Tx, reqID, status, decidedBy string, at time.Time) error {
	tag, err := tx.Exec(ctx, `
		update join_requests
		set status = $2, decided_by = $3::uuid, decided_at = $4
		where id = $1::uuid and status = 'pending'`, reqID, status, decidedBy, at)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: join request is no longer pending", ErrNotFound)
	}
	return nil
}
