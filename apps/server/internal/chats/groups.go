package chats

// Group and broadcast-channel lifecycle.
//
// Every method here is reachable from a route and every one of them resolves
// the caller's permissions before writing. The authorization split is the one
// internal/perms defines, kept intact:
//
//   - CanManageMembers covers adding and removing people.
//   - CanManageAdmins covers changing roles and per-member permission
//     overrides, so being allowed to add people never implies being allowed to
//     hand out authority.
//   - CanEditChat covers title, description, avatar and slow mode.
//
// On top of that sits the rank model in guards.go: a member may only act on
// someone strictly below them, a grant requires the granter to already hold the
// permission, and the owner row is immutable except through TransferOwnership.
//
// The service deliberately contains no group-specific SQL; every write goes
// through the store, which keeps member_count correct in the same transaction.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"bloom/server/internal/audit"
	"bloom/server/internal/perms"
	"bloom/server/internal/store"
)

// MaxGroupTitleLen and MaxDescriptionLen bound what a client can store. They are
// generous for human text and small enough that a chat-list row stays cheap to
// render and to push over the wire.
const (
	MaxGroupTitleLen    = 128
	MaxDescriptionLen   = 1024
	MaxGroupMemberBatch = 500
	MaxSlowModeSeconds  = 86400
)

// CreateGroupReq is the request body for creating a group or a channel.
type CreateGroupReq struct {
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	AvatarFileID string   `json:"avatar_file_id"`
	Kind         string   `json:"kind"`
	MemberIDs    []string `json:"member_ids"`
}

// MemberDTO is one member-list row.
type MemberDTO struct {
	UserID       string  `json:"user_id"`
	Role         string  `json:"role"`
	Username     string  `json:"username"`
	DisplayName  string  `json:"display_name"`
	AvatarFileID *string `json:"avatar_file_id,omitempty"`
	JoinedAt     string  `json:"joined_at"`
	// Permissions is this member's effective set for this conversation, resolved
	// the same way the authorization check resolves it: role defaults narrowed by
	// the chat kind, then adjusted by the member's overrides. It is sent for the
	// same reason MyPermissions is — a permission editor cannot render a
	// checkbox from a role name without becoming a second copy of the rules, and
	// a member's real capabilities are not a function of their role alone.
	Permissions []string `json:"permissions"`
}

// InfoDTO is the full chat-info payload: the conversation, a page of its
// members, and the caller's own resolved authority over it.
//
// MyPermissions is included because a client cannot derive it: the effective set
// is the role defaults narrowed by the conversation kind and then adjusted by
// overrides, and reimplementing that in TypeScript would mean a second copy of
// the rules that could drift from the server's. The server sends the answer and
// the client renders it, which is also what lets the admin UI grey out a control
// instead of letting someone tap it and collect a 403.
type InfoDTO struct {
	ID              string      `json:"id"`
	Kind            string      `json:"kind"`
	Title           string      `json:"title"`
	Description     string      `json:"description"`
	AvatarFileID    *string     `json:"avatar_file_id,omitempty"`
	OwnerID         string      `json:"owner_id"`
	MemberCount     int         `json:"member_count"`
	SlowModeSeconds int         `json:"slow_mode_seconds"`
	MyRole          string      `json:"my_role"`
	MyPermissions   []string    `json:"my_permissions"`
	Members         []MemberDTO `json:"members"`
	MembersOffset   int         `json:"members_offset"`
	HasMoreMembers  bool        `json:"has_more_members"`
	// DiscussionsEnabled reports whether this channel accepts new replies. It
	// travels with the info payload rather than behind its own request because
	// the client needs it to decide whether to render the affordance at all —
	// deciding that from a separate fetch would flash the affordance in and then
	// take it away for every admin who opened a quiet channel.
	DiscussionsEnabled bool `json:"discussions_enabled"`
}

// authorize resolves the caller's permission set for a conversation.
//
// need == "" asserts membership only. A non-member is ErrNotMember rather than
// ErrForbidden so a probe cannot use the error to discover that a chat exists.
func (s *Service) authorize(ctx context.Context, userID, chatID string, need perms.Permission) (perms.Set, perms.Role, error) {
	row, err := s.db.MemberAuthz(ctx, userID, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "", ErrNotMember
	}
	if err != nil {
		return nil, "", fmt.Errorf("chats: membership check: %w", err)
	}
	role := perms.Role(row.Role)
	set := perms.EffectiveFromKeys(row.Kind, role, row.Grant, row.Revoke)
	if need != "" && !set.Has(need) {
		return nil, "", fmt.Errorf("%w: %s", ErrForbidden, need)
	}
	return set, role, nil
}

// CreateGroup creates a group (or a channel, when Kind is "channel") with the
// caller as its sole owner and MemberIDs as plain members.
//
// No permission is required: creating a chat is not an act within an existing
// chat, and the creator becomes the only person who can immediately grant
// anything. Member ids are not pre-validated — a batch naming one unknown user
// fails as a unit rather than silently adding the rest.
func (s *Service) CreateGroup(ctx context.Context, uid string, req CreateGroupReq) (*DTO, error) {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "group"
	}
	if kind != "group" && kind != "channel" {
		return nil, fmt.Errorf("%w: kind must be group or channel", ErrInvalid)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || len(title) > MaxGroupTitleLen {
		return nil, fmt.Errorf("%w: title required, max %d chars", ErrInvalid, MaxGroupTitleLen)
	}
	desc := strings.TrimSpace(req.Description)
	if len(desc) > MaxDescriptionLen {
		return nil, fmt.Errorf("%w: description max %d chars", ErrInvalid, MaxDescriptionLen)
	}
	if len(req.MemberIDs) > MaxGroupMemberBatch {
		return nil, fmt.Errorf("%w: at most %d members per request", ErrInvalid, MaxGroupMemberBatch)
	}
	members := dedupe(req.MemberIDs)
	for _, id := range members {
		if id == uid {
			// The creator is already the owner; listing them again would be a
			// no-op insert, so drop it rather than making the count wrong.
			members = remove(members, id)
			break
		}
	}

	chat, err := s.db.CreateGroup(ctx, store.CreateGroupParams{
		Kind:         kind,
		Title:        title,
		Description:  desc,
		AvatarFileID: strings.TrimSpace(req.AvatarFileID),
		OwnerID:      uid,
		MemberIDs:    members,
	})
	if err != nil {
		return nil, err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionChatCreate,
		TargetKind: audit.TargetChat,
		TargetID:   chat.ID,
		Detail: map[string]any{
			"kind":         kind,
			"title":        title,
			"member_count": len(members) + 1, // members plus the owner
		},
	})
	return s.dtoByID(ctx, uid, chat.ID)
}

// Info returns the conversation, a page of members, and the caller's authority.
func (s *Service) Info(ctx context.Context, uid, chatID string, limit, offset int) (*InfoDTO, error) {
	set, role, err := s.authorize(ctx, uid, chatID, "")
	if err != nil {
		return nil, err
	}
	chat, err := s.db.GetChat(ctx, chatID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	// One extra row tells us whether there is a next page without a second
	// COUNT, which would be a full scan on a 200k-member group.
	rows, err := s.db.ListMembers(ctx, chatID, limit+1, offset)
	if err != nil {
		return nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	out := &InfoDTO{
		ID:                 chat.ID,
		Kind:               chat.Kind,
		Title:              deref(chat.Title),
		Description:        chat.Description,
		AvatarFileID:       chat.AvatarFileID,
		OwnerID:            chat.OwnerID,
		MemberCount:        chat.MemberCount,
		SlowModeSeconds:    chat.SlowModeSeconds,
		MyRole:             string(role),
		MyPermissions:      set.Keys(),
		Members:            make([]MemberDTO, 0, len(rows)),
		MembersOffset:      offset,
		HasMoreMembers:     hasMore,
		DiscussionsEnabled: chat.DiscussionsEnabled,
	}
	for i := range rows {
		m := &rows[i]
		dto := MemberDTO{
			UserID:       m.UserID,
			Role:         m.Role,
			Username:     m.Username,
			DisplayName:  m.DisplayName,
			AvatarFileID: m.AvatarFileID,
			JoinedAt:     m.JoinedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
			// Same resolution the authorization path uses, with the row's own
			// overrides: a member who was granted can_post in a channel holds it
			// even though the channel's rank floor says members cannot.
			Permissions: perms.EffectiveFromKeys(chat.Kind, perms.Role(m.Role), m.Grant, m.Revoke).Keys(),
		}
		out.Members = append(out.Members, dto)
	}
	return out, nil
}

// requireUUIDs rejects a malformed id before it reaches a uuid cast in a query.
//
// Every id below is interpolated into a `$1::uuid` parameter, and Postgres
// answers a non-uuid with a syntax error (SQLSTATE 22P02) that no error mapping
// in the stack recognizes. Left alone that surfaces as a 500, so a client that
// sent a bad id is told the server is broken. A well-formed id that names nobody
// is a different case and stays a 404: this only catches what was never an id.
func requireUUIDs(field string, ids ...string) error {
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			return fmt.Errorf("%w: %s must be a uuid", ErrInvalid, field)
		}
	}
	return nil
}

// AddMembers adds users as plain members. Requires CanManageMembers.
//
// The batch is all-or-nothing: if any id is not a real user the transaction
// rolls back, so a partially-applied invite can never be observed.
func (s *Service) AddMembers(ctx context.Context, uid, chatID string, ids []string) (int, error) {
	if _, _, err := s.authorize(ctx, uid, chatID, perms.CanManageMembers); err != nil {
		return 0, err
	}
	ids = dedupe(ids)
	if len(ids) == 0 {
		return 0, nil
	}
	if len(ids) > MaxGroupMemberBatch {
		return 0, fmt.Errorf("%w: at most %d members per request", ErrInvalid, MaxGroupMemberBatch)
	}
	if err := requireUUIDs("user_ids", ids...); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if id == uid {
			ids = remove(ids, id)
		}
	}
	n, err := s.db.AddMembers(ctx, chatID, ids)
	if errors.Is(err, store.ErrNotFound) {
		// Translated rather than passed up: the store sentinel is a different
		// error from this package's, and the handler maps only ours. Left as-is a
		// perfectly ordinary "that user does not exist" matched nothing and came
		// back as a 500.
		return 0, ErrNotFound
	}
	if err != nil {
		return n, err
	}
	// The full list of who was let in goes in the detail, not just the count: the
	// question this row answers is "who else is in this group", and a count
	// cannot answer it. It is bounded by MaxGroupMemberBatch, so the jsonb stays
	// a few tens of kilobytes on the largest possible request.
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionMembersAdd,
		TargetKind: audit.TargetChat,
		TargetID:   chatID,
		Detail:     map[string]any{"user_ids": ids, "count": n},
	})
	return n, nil
}

// RemoveMember removes one member. Requires CanManageMembers and a target
// strictly below the caller.
//
// The owner cannot be removed: a group with no owner has nobody who can
// promote, demote, or delete it. Use TransferOwnership to hand it over.
func (s *Service) RemoveMember(ctx context.Context, uid, chatID, targetID string) error {
	_, actorRole, err := s.authorize(ctx, uid, chatID, perms.CanManageMembers)
	if err != nil {
		return err
	}
	if err := requireUUIDs("userId", targetID); err != nil {
		return err
	}
	return s.withTarget(ctx, chatID, targetID, actorRole, func(targetRole perms.Role) error {
		if targetRole == perms.RoleOwner {
			return fmt.Errorf("%w: the owner cannot be removed; transfer ownership instead", ErrForbidden)
		}
		if _, err := s.db.RemoveMember(ctx, chatID, targetID); err != nil {
			return err
		}
		// Close the target's sockets now rather than at the gateway's next
		// sweep: until its snapshot is corrected it would keep receiving the
		// group's traffic.
		s.revoke(targetID, chatID)
		audit.Record(ctx, s.audit, audit.Entry{
			Actor:      uid,
			Action:     audit.ActionMembersRemove,
			TargetKind: audit.TargetChat,
			TargetID:   chatID,
			Detail:     map[string]any{"user_id": targetID},
		})
		return nil
	})
}

// SetRole changes one member's role to admin or member. Requires
// CanManageAdmins, a target strictly below the caller, and a new rank strictly
// below the caller's own.
//
// 'owner' is rejected with a pointer at TransferOwnership rather than being
// quietly accepted, so a client that offers an "owner" option gets a clear
// error instead of creating a group with two owners.
func (s *Service) SetRole(ctx context.Context, uid, chatID, targetID, role string) error {
	set, actorRole, err := s.authorize(ctx, uid, chatID, perms.CanManageAdmins)
	if err != nil {
		return err
	}
	if err := requireUUIDs("userId", targetID); err != nil {
		return err
	}
	_ = set
	newRole, err := assignable(actorRole, perms.Role(role))
	if err != nil {
		return err
	}
	return s.withTarget(ctx, chatID, targetID, actorRole, func(targetRole perms.Role) error {
		if targetRole == perms.RoleOwner {
			return fmt.Errorf("%w: the owner cannot be demoted; transfer ownership instead", ErrForbidden)
		}
		if err := s.db.SetMemberRole(ctx, chatID, targetID, string(newRole)); err != nil {
			return err
		}
		audit.Record(ctx, s.audit, audit.Entry{
			Actor:      uid,
			Action:     audit.ActionMemberRole,
			TargetKind: audit.TargetChat,
			TargetID:   chatID,
			// The old rank is the interesting half: an escalation from member to
			// admin is the event worth finding later.
			Detail: map[string]any{
				"user_id":   targetID,
				"role":      string(newRole),
				"prev_role": string(targetRole),
			},
		})
		return nil
	})
}

// SetMemberPerms replaces one member's grant/revoke overrides. Requires
// CanManageAdmins and a target strictly below the caller.
//
// Unknown permission keys are rejected here rather than stored: this is the only
// production caller of perms.ParseKeys, and it is the boundary the migration
// comment relies on. A stored typo would look like it applied while changing
// nobody's authority, and the person who typed it would have no way to notice.
func (s *Service) SetMemberPerms(ctx context.Context, uid, chatID, targetID string, grant, revoke []string) error {
	actorSet, actorRole, err := s.authorize(ctx, uid, chatID, perms.CanManageAdmins)
	if err != nil {
		return err
	}
	if err := requireUUIDs("userId", targetID); err != nil {
		return err
	}
	grants, err := perms.ParseKeys(grant)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	revokes, err := perms.ParseKeys(revoke)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	// A JSON body that omits the key, or sends an explicit null, decodes to a nil
	// slice, which pgx would send as SQL NULL — and grant_perms/revoke_perms are
	// NOT NULL. Normalizing to empty here keeps "no overrides" expressible, which
	// is both the common case and the way an admin clears a member's row.
	if grant == nil {
		grant = []string{}
	}
	if revoke == nil {
		revoke = []string{}
	}
	// A grant is only accepted for a permission the granter already holds.
	if err := grantable(actorSet, grants); err != nil {
		return err
	}
	// The same key in both lists would be a contradiction; the read path applies
	// revoke last so revoke would silently win, which is not something to leave
	// to a client's accident.
	if dup := firstOverlap(grants, revokes); dup != "" {
		return fmt.Errorf("%w: %q is both granted and revoked", ErrInvalid, dup)
	}
	return s.withTarget(ctx, chatID, targetID, actorRole, func(perms.Role) error {
		if err := s.db.SetMemberPerms(ctx, chatID, targetID, grant, revoke); err != nil {
			return err
		}
		// This is the authority grant/revoke vector, and the row carries the
		// member's resulting overrides verbatim: a reviewer's question is "what
		// can this person actually do now", which the role alone would not answer
		// and the previous state is not recoverable from the row after the fact.
		audit.Record(ctx, s.audit, audit.Entry{
			Actor:      uid,
			Action:     audit.ActionMemberPerms,
			TargetKind: audit.TargetChat,
			TargetID:   chatID,
			Detail: map[string]any{
				"user_id": targetID,
				"grant":   grants,
				"revoke":  revokes,
			},
		})
		return nil
	})
}

// UpdateGroup writes title, description, avatar and slow mode. Requires
// CanEditChat; every field is optional and an omitted field is left alone.
func (s *Service) UpdateGroup(ctx context.Context, uid, chatID string, title, description, avatarFileID *string, slowModeSeconds *int) error {
	if _, _, err := s.authorize(ctx, uid, chatID, perms.CanEditChat); err != nil {
		return err
	}
	if title != nil {
		t := strings.TrimSpace(*title)
		if t == "" || len(t) > MaxGroupTitleLen {
			return fmt.Errorf("%w: title required, max %d chars", ErrInvalid, MaxGroupTitleLen)
		}
		title = &t
	}
	if description != nil {
		d := strings.TrimSpace(*description)
		if len(d) > MaxDescriptionLen {
			return fmt.Errorf("%w: description max %d chars", ErrInvalid, MaxDescriptionLen)
		}
		description = &d
	}
	if slowModeSeconds != nil {
		if *slowModeSeconds < 0 || *slowModeSeconds > MaxSlowModeSeconds {
			return fmt.Errorf("%w: slow mode must be 0..%d seconds", ErrInvalid, MaxSlowModeSeconds)
		}
	}
	return s.db.UpdateChatMeta(ctx, chatID, title, description, avatarFileID, slowModeSeconds)
}

// Leave removes the caller from a group they no longer want to be in.
//
// The owner cannot leave, because that would leave a group nobody can
// administer. TransferOwnership is the way out.
func (s *Service) Leave(ctx context.Context, uid, chatID string) error {
	_, role, err := s.authorize(ctx, uid, chatID, "")
	if err != nil {
		return err
	}
	if role == perms.RoleOwner {
		return fmt.Errorf("%w: the owner cannot leave; transfer ownership instead", ErrForbidden)
	}
	if _, err := s.db.RemoveMember(ctx, chatID, uid); err != nil {
		return err
	}
	// A member who leaves is as entitled as a member who was removed.
	s.revoke(uid, chatID)
	return nil
}

// TransferOwnership hands a group to another member in a single transaction:
// the recipient becomes owner and the previous owner drops to admin.
//
// Both halves happen together on purpose. Promoting first would leave a window
// with two owners — during which the old owner still passes the
// "is this the owner" checks — and demoting first would leave a window with
// none, during which nobody can promote the recipient at all.
func (s *Service) TransferOwnership(ctx context.Context, uid, chatID, newOwnerID string) error {
	_, role, err := s.authorize(ctx, uid, chatID, "")
	if err != nil {
		return err
	}
	if err := requireUUIDs("userId", newOwnerID); err != nil {
		return err
	}
	if role != perms.RoleOwner {
		return fmt.Errorf("%w: only the owner can transfer ownership", ErrForbidden)
	}
	if newOwnerID == uid {
		return fmt.Errorf("%w: already the owner", ErrInvalid)
	}
	targetRole, err := s.db.GetMemberRole(ctx, chatID, newOwnerID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: user is not a member", ErrInvalid)
	}
	if err != nil {
		return err
	}
	if targetRole == string(perms.RoleOwner) {
		return fmt.Errorf("%w: user is already the owner", ErrInvalid)
	}
	if err := s.db.TransferOwnership(ctx, chatID, uid, newOwnerID); err != nil {
		return err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionOwnershipTransfer,
		TargetKind: audit.TargetChat,
		TargetID:   chatID,
		Detail:     map[string]any{"previous_owner_id": uid, "new_owner_id": newOwnerID},
	})
	return nil
}

// withTarget resolves the target's current rank and runs fn under the
// below-the-caller guard, so the three "act on someone else" operations share
// one implementation of the rank rule instead of three copies that could drift.
func (s *Service) withTarget(ctx context.Context, chatID, targetID string, actorRole perms.Role, fn func(targetRole perms.Role) error) error {
	targetRole, err := s.db.GetMemberRole(ctx, chatID, targetID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := requireBelow(actorRole, perms.Role(targetRole)); err != nil {
		return err
	}
	return fn(perms.Role(targetRole))
}

// helpers -------------------------------------------------------------------------------

func dedupe(in []string) []string {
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

func remove(in []string, drop string) []string {
	out := in[:0]
	for _, s := range in {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

func firstOverlap(grant, revoke []perms.Permission) string {
	revoked := make(map[perms.Permission]struct{}, len(revoke))
	for _, p := range revoke {
		revoked[p] = struct{}{}
	}
	for _, p := range grant {
		if _, ok := revoked[p]; ok {
			return string(p)
		}
	}
	return ""
}
