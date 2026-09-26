package chats

// Unit tests for the rank guards. These are the rules that decide who may act on
// whom, and they are the rules a group can be seized through, so they are
// asserted directly rather than only through the service's end-to-end behavior.

import (
	"errors"
	"testing"

	"morse/server/internal/perms"
)

func TestOutranksIsStrictlyAbove(t *testing.T) {
	cases := []struct {
		actor, target perms.Role
		want          bool
	}{
		{perms.RoleOwner, perms.RoleAdmin, true},
		{perms.RoleOwner, perms.RoleMember, true},
		{perms.RoleOwner, perms.RoleOwner, false},
		{perms.RoleAdmin, perms.RoleMember, true},
		{perms.RoleAdmin, perms.RoleAdmin, false},
		{perms.RoleAdmin, perms.RoleOwner, false},
		{perms.RoleMember, perms.RoleMember, false},
		{perms.RoleMember, perms.RoleAdmin, false},
	}
	for _, c := range cases {
		if got := outranks(c.actor, c.target); got != c.want {
			t.Errorf("outranks(%s, %s) = %v, want %v", c.actor, c.target, got, c.want)
		}
	}
}

// The property that makes the model safe is not any single row above but that
// no role can reach its own rank: without strictness an admin could remove a
// peer admin, so two admins colliding over a group would be a coin flip and an
// admin's membership would not be durable.
func TestNoRoleCanActOnItsPeers(t *testing.T) {
	for _, r := range []perms.Role{perms.RoleOwner, perms.RoleAdmin, perms.RoleMember} {
		if outranks(r, r) {
			t.Errorf("%s can act on a peer of the same rank", r)
		}
	}
}

func TestAssignableRejectsOwnerAndAboveSelf(t *testing.T) {
	// Ownership is never assignable through the role path; it moves only via
	// transfer, which is a single transaction rather than a promotion that could
	// briefly produce two owners.
	if _, err := assignable(perms.RoleOwner, perms.RoleOwner); !errors.Is(err, ErrInvalid) {
		t.Errorf("assignable(owner, owner) err = %v, want ErrInvalid", err)
	}
	if _, err := assignable(perms.RoleAdmin, perms.RoleOwner); !errors.Is(err, ErrInvalid) {
		t.Errorf("assignable(admin, owner) err = %v, want ErrInvalid", err)
	}
	// An admin cannot mint a peer, only a member.
	if _, err := assignable(perms.RoleAdmin, perms.RoleAdmin); !errors.Is(err, ErrForbidden) {
		t.Errorf("assignable(admin, admin) err = %v, want ErrForbidden", err)
	}
	if got, err := assignable(perms.RoleAdmin, perms.RoleMember); err != nil || got != perms.RoleMember {
		t.Errorf("assignable(admin, member) = %v, %v; want member, nil", got, err)
	}
	if got, err := assignable(perms.RoleOwner, perms.RoleAdmin); err != nil || got != perms.RoleAdmin {
		t.Errorf("assignable(owner, admin) = %v, %v; want admin, nil", got, err)
	}
	// An unrecognized role is rejected rather than silently becoming a member.
	if _, err := assignable(perms.RoleOwner, "wizard"); !errors.Is(err, ErrInvalid) {
		t.Errorf("assignable(owner, wizard) err = %v, want ErrInvalid", err)
	}
}

// The anti-escalation rule: a granter can only hand out what they hold. Without
// it, CanManageAdmins is a springboard — a single admin could assemble a
// permission set they were themselves never granted and install it on a
// collaborator, then act through them.
func TestGrantableRequiresTheGranterToHoldIt(t *testing.T) {
	admin := perms.Defaults(perms.RoleAdmin)
	if err := grantable(admin, []perms.Permission{perms.CanManageMembers}); err != nil {
		t.Errorf("granting a held permission: %v", err)
	}
	// CanManageAdmins is the one power an admin does not hold by default, so an
	// admin must not be able to hand it to anyone.
	if err := grantable(admin, []perms.Permission{perms.CanManageAdmins}); !errors.Is(err, ErrForbidden) {
		t.Errorf("granting an unheld permission err = %v, want ErrForbidden", err)
	}
	owner := perms.Defaults(perms.RoleOwner)
	if err := grantable(owner, perms.All()); err != nil {
		t.Errorf("owner granting everything: %v", err)
	}
}

// Revokes are never subject to the anti-escalation check, because a revoke can
// only reduce authority. That asymmetry is the point: it is what lets an admin
// clean up after a mistake without first having to out-rank the mistake.
func TestGrantableIgnoresRevokes(t *testing.T) {
	member := perms.Defaults(perms.RoleMember)
	// A member holds neither CanManageAdmins nor CanDeleteChat, so a grant of
	// either is refused...
	if err := grantable(member, []perms.Permission{perms.CanDeleteChat}); !errors.Is(err, ErrForbidden) {
		t.Errorf("member granting an unheld permission err = %v, want ErrForbidden", err)
	}
	// ...and grantable is not even consulted for revokes, which the service
	// handles by never passing them here.
	if err := grantable(member, nil); err != nil {
		t.Errorf("empty grant: %v", err)
	}
}

func TestRequireBelowRejectsPeersAndAbove(t *testing.T) {
	if err := requireBelow(perms.RoleOwner, perms.RoleAdmin); err != nil {
		t.Errorf("owner over admin: %v", err)
	}
	if err := requireBelow(perms.RoleOwner, perms.RoleOwner); !errors.Is(err, ErrForbidden) {
		t.Errorf("owner over owner err = %v, want ErrForbidden", err)
	}
	if err := requireBelow(perms.RoleAdmin, perms.RoleOwner); !errors.Is(err, ErrForbidden) {
		t.Errorf("admin over owner err = %v, want ErrForbidden", err)
	}
}

func TestFirstOverlapFindsContradictoryKeys(t *testing.T) {
	if got := firstOverlap(nil, nil); got != "" {
		t.Errorf("no overlap = %q, want empty", got)
	}
	if got := firstOverlap(
		[]perms.Permission{perms.CanPost, perms.CanPinMessages},
		[]perms.Permission{perms.CanPinMessages},
	); got != string(perms.CanPinMessages) {
		t.Errorf("overlap = %q, want %q", got, perms.CanPinMessages)
	}
}

func TestDedupeAndRemove(t *testing.T) {
	got := dedupe([]string{"a", "b", "a", "c", "b"})
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("dedupe = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dedupe = %v, want %v", got, want)
		}
	}
	if got := remove([]string{"a", "b", "a"}, "a"); len(got) != 1 || got[0] != "b" {
		t.Errorf("remove = %v, want [b]", got)
	}
}
