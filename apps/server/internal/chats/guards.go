package chats

// Rank guards for group member management.
//
// These are deliberately pure functions over roles and permission sets with no
// database, no clock and no config, for the same reason internal/perms is: the
// rules that decide who may act on whom are the rules worth testing exhaustively,
// and they should be testable without standing up Postgres.
//
// They encode three rules that perms alone does not:
//
//   - A member may only act on someone strictly below them. perms answers "may
//     this role manage members"; it cannot answer "may this admin remove that
//     other admin", which is a question about the two actors, not one.
//   - Authority cannot be manufactured. A grant is only accepted for a
//     permission the granter already holds, so CanManageAdmins cannot be used as
//     a springboard to assemble a permission the granter never had.
//   - The owner row is immutable. A group has exactly one owner, created with
//     the group and moved only by TransferOwnership, so every "is this the last
//     owner" question collapses into "is this the owner" — a case that cannot be
//     lost to a race between two concurrent demotions.

import (
	"fmt"

	"bloom/server/internal/perms"
)

// outranks reports whether actor may act on target's membership row: strictly
// higher rank, never equal.
//
// Equality is excluded on purpose. Two admins are peers, so an admin must not
// be able to remove or demote another admin — otherwise any admin could seize
// a group by promoting a second admin and then removing them, and an admin
// could be removed by a peer they never saw coming.
func outranks(actor, target perms.Role) bool {
	return actor.AtLeast(target) && actor != target
}

// assignable reports the role an actor may hand out.
//
// Only a rank strictly below the actor's own is assignable, and 'owner' is never
// assignable through this path at all: ownership moves only through
// TransferOwnership, which is a single transaction that hands the role over
// rather than a promotion that briefly produces two owners or none.
func assignable(actor, newRole perms.Role) (perms.Role, error) {
	if !newRole.Valid() {
		return "", fmt.Errorf("%w: unknown role %q", ErrInvalid, newRole)
	}
	if newRole == perms.RoleOwner {
		return "", fmt.Errorf("%w: use transfer-ownership to hand over the group", ErrInvalid)
	}
	if !outranks(actor, newRole) {
		return "", fmt.Errorf("%w: cannot assign role %q", ErrForbidden, newRole)
	}
	return newRole, nil
}

// grantable rejects a permission the granter does not themselves hold.
//
// Only grants are checked. A revoke can only ever take authority away, so
// allowing it unconditionally is what makes it useful for an admin cleaning up
// after a mistake; a grant, by contrast, is the one direction in which this
// check is the whole point.
func grantable(actor perms.Set, grants []perms.Permission) error {
	for _, p := range grants {
		if !actor.Has(p) {
			return fmt.Errorf("%w: cannot grant %q without holding it", ErrForbidden, p)
		}
	}
	return nil
}

// requireBelow is the shared guard for the three operations that act on
// somebody else's membership row (remove, change role, change overrides). It
// reports a uniform error for every way the target is out of reach so a caller
// probing for a way to escalate gets no more information than "not permitted".
func requireBelow(actor, target perms.Role) error {
	if outranks(actor, target) {
		return nil
	}
	return fmt.Errorf("%w: target member is not below you", ErrForbidden)
}
