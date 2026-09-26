package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// AuthzRow is everything needed to resolve one member's permissions in one
// conversation: the kind (which carries the structural rules), the member's
// role, and the member's sparse grant/revoke overrides.
type AuthzRow struct {
	Kind   string
	Role   string
	Grant  []string
	Revoke []string
}

// MemberAuthz loads the caller's authorization context for a conversation, or
// ErrNotFound when they are not a member.
//
// It is one query, and the override columns are LEFT JOINed, so the common case
// — a member with no overrides, which is every member of any chat that has
// never had one — costs exactly what the bare membership check it replaces
// cost. conversation_member_permissions is sparse by design (a 200k-member
// group normally holds no rows at all), so the left join is not a scan.
//
// The kind and role columns are read here rather than by two separate lookups
// because resolving a permission needs both, and a caller that fetched them
// separately would have two round trips and could observe them disagreeing if
// the role changed in between.
func (db *DB) MemberAuthz(ctx context.Context, userID, chatID string) (*AuthzRow, error) {
	var out AuthzRow
	err := db.Pool.QueryRow(ctx, `
		select c.kind, cm.role, pmp.grant_perms, pmp.revoke_perms
		from conversation_members cm
		join conversations c on c.id = cm.conversation_id
		left join conversation_member_permissions pmp
			on pmp.conversation_id = cm.conversation_id and pmp.user_id = cm.user_id
		where cm.conversation_id = $1::uuid and cm.user_id = $2::uuid`,
		chatID, userID).Scan(&out.Kind, &out.Role, &out.Grant, &out.Revoke)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}
