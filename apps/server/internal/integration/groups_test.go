//go:build integration

package integration

// Group lifecycle against the real database.
//
// The focus is the parts that are easy to get subtly wrong and impossible to
// notice in a UI: that member_count never drifts, that a group can never be left
// without an owner, and that the rank guards actually hold against a service
// that is otherwise perfectly willing to do what it is told.

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/chats"
	"bloom/server/internal/perms"
	"bloom/server/internal/store"
)

// TestGroupCreateEstablishesTheOwnerInvariant covers the state a group must be
// in the instant it is created: exactly one owner, everyone else a plain member,
// and member_count equal to the number of rows actually written.
//
// The creator appearing in their own member_ids is checked here too, because the
// obvious implementation would insert them twice and then set member_count from
// len(ids) — leaving the denormalized count permanently one too high.
func TestGroupCreateEstablishesTheOwnerInvariant(t *testing.T) {
	env := infra(t)
	owner, a, b := env.newUser(t), env.newUser(t), env.newUser(t)

	dto, err := env.chats.CreateGroup(ctx, owner.ID, chats.CreateGroupReq{
		Title:     "Launch",
		MemberIDs: []string{a.ID, b.ID, owner.ID, a.ID},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	owners, err := env.db.CountOwners(ctx, dto.ID)
	if err != nil {
		t.Fatalf("CountOwners: %v", err)
	}
	if owners != 1 {
		t.Errorf("owners = %d, want exactly 1", owners)
	}
	for _, u := range []*store.User{a, b} {
		role, err := env.db.GetMemberRole(ctx, dto.ID, u.ID)
		if err != nil {
			t.Fatalf("GetMemberRole: %v", err)
		}
		if role != string(perms.RoleMember) {
			t.Errorf("initial role for %s = %q, want member", u.ID, role)
		}
	}
	chat, err := env.db.GetChat(ctx, dto.ID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if chat.MemberCount != 3 {
		t.Errorf("member_count = %d, want 3 (deduplicated creator and members)", chat.MemberCount)
	}
	if chat.Kind != "group" {
		t.Errorf("kind = %q, want group", chat.Kind)
	}
}

// A batch naming one unknown user must fail as a unit. Silently dropping the bad
// id and adding the rest is worse than an error: the caller believes everyone
// was invited, and the person who was not finds out by never appearing in the
// group.
func TestGroupCreateRejectsUnknownMemberAtomically(t *testing.T) {
	env := infra(t)
	owner, a := env.newUser(t), env.newUser(t)

	_, err := env.chats.CreateGroup(ctx, owner.ID, chats.CreateGroupReq{
		Title:     "Doomed",
		MemberIDs: []string{a.ID, uuid.NewString()},
	})
	if err == nil {
		t.Fatal("CreateGroup with an unknown member id: want error")
	}
}

// TestGroupCreateValidatesInput covers the cheap rejections, so a malformed
// group never reaches the database.
func TestGroupCreateValidatesInput(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	cases := []struct {
		name string
		req  chats.CreateGroupReq
	}{
		{"empty title", chats.CreateGroupReq{}},
		{"blank title", chats.CreateGroupReq{Title: "   "}},
		{"bad kind", chats.CreateGroupReq{Title: "X", Kind: "broadcast"}},
	}
	for _, c := range cases {
		if _, err := env.chats.CreateGroup(ctx, owner.ID, c.req); !errors.Is(err, chats.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", c.name, err)
		}
	}
}

// TestInfoReportsTheCallersResolvedAuthority is the contract the client admin UI
// depends on: the server, not the client, decides which controls are enabled.
func TestInfoReportsTheCallersResolvedAuthority(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, member.ID)

	ownerInfo, err := env.chats.Info(ctx, owner.ID, chatID, 0, 0)
	if err != nil {
		t.Fatalf("owner info: %v", err)
	}
	if ownerInfo.MyRole != string(perms.RoleOwner) {
		t.Errorf("owner my_role = %q", ownerInfo.MyRole)
	}
	ownerSet := perms.EffectiveFromKeys("group", perms.RoleOwner, nil, nil)
	if len(ownerInfo.MyPermissions) != len(ownerSet.Keys()) {
		t.Errorf("owner permissions = %v, want %v", ownerInfo.MyPermissions, ownerSet.Keys())
	}
	if !contains(ownerInfo.MyPermissions, string(perms.CanManageMembers)) {
		t.Error("owner is missing can_manage_members")
	}

	memberInfo, err := env.chats.Info(ctx, member.ID, chatID, 0, 0)
	if err != nil {
		t.Fatalf("member info: %v", err)
	}
	if memberInfo.MyRole != string(perms.RoleMember) {
		t.Errorf("member my_role = %q, want member", memberInfo.MyRole)
	}
	if contains(memberInfo.MyPermissions, string(perms.CanManageMembers)) {
		t.Error("a plain member was granted can_manage_members")
	}
	if memberInfo.MemberCount != 2 {
		t.Errorf("member_count = %d, want 2", memberInfo.MemberCount)
	}
	if len(memberInfo.Members) != 2 {
		t.Errorf("members page = %d rows, want 2", len(memberInfo.Members))
	}
	// The member list is ordered by rank, so the owner leads.
	if memberInfo.Members[0].UserID != owner.ID {
		t.Errorf("first member = %s, want the owner", memberInfo.Members[0].UserID)
	}
}

// A non-member must not be able to tell a chat that exists from one that does
// not, so Info reports the same error for both.
func TestInfoHidesExistenceFromNonMembers(t *testing.T) {
	env := infra(t)
	owner, outsider := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Private", owner.ID)

	if _, err := env.chats.Info(ctx, outsider.ID, chatID, 0, 0); !errors.Is(err, chats.ErrNotMember) {
		t.Errorf("outsider info: err = %v, want ErrNotMember", err)
	}
	_, err := env.chats.Info(ctx, outsider.ID, uuid.NewString(), 0, 0)
	if !errors.Is(err, chats.ErrNotMember) {
		t.Errorf("missing chat info: err = %v, want ErrNotMember", err)
	}
}

// TestMemberManagementRequiresThePermission checks the CanManageMembers gate:
// being able to post in a group is not being able to change its membership.
func TestMemberManagementRequiresThePermission(t *testing.T) {
	env := infra(t)
	owner, member, outsider := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, member.ID)

	if _, err := env.chats.AddMembers(ctx, member.ID, chatID, []string{outsider.ID}); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("member adding someone: err = %v, want ErrForbidden", err)
	}
	if err := env.chats.RemoveMember(ctx, member.ID, chatID, owner.ID); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("member removing the owner: err = %v, want ErrForbidden", err)
	}
	added, err := env.chats.AddMembers(ctx, owner.ID, chatID, []string{member.ID, outsider.ID})
	if err != nil {
		t.Fatalf("owner adding members: %v", err)
	}
	if added != 1 {
		t.Errorf("added = %d, want 1 (member.ID was already in)", added)
	}
}

// TestMalformedTargetIDIsRejectedAsInvalid: every target id lands in a
// `$1::uuid` parameter, and a non-uuid comes back from Postgres as a syntax
// error (SQLSTATE 22P02) that nothing in the stack maps. Unchecked, a client that
// sent a typo got a 500 and a server log line about chat op failed, which reads
// as the server's fault rather than the request's.
//
// The check is deliberately narrow. A well-formed id naming nobody is still
// ErrNotFound, because "no such member" is a different answer from "that was not
// an id".
func TestMalformedTargetIDIsRejectedAsInvalid(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, member.ID)

	const bad = "<the ui account user id>" // what a shell placeholder pastes in

	if _, err := env.chats.AddMembers(ctx, owner.ID, chatID, []string{bad}); !errors.Is(err, chats.ErrInvalid) {
		t.Errorf("AddMembers with a malformed id: err = %v, want ErrInvalid", err)
	}
	// One good id alongside the bad one must not let the batch through: the
	// guarantee that a partial invite is unobservable includes this case.
	if added, err := env.chats.AddMembers(ctx, owner.ID, chatID, []string{env.newUser(t).ID, bad}); !errors.Is(err, chats.ErrInvalid) {
		t.Errorf("AddMembers with a mixed batch: added = %d, err = %v, want ErrInvalid", added, err)
	}
	for name, call := range map[string]func() error{
		"RemoveMember": func() error { return env.chats.RemoveMember(ctx, owner.ID, chatID, bad) },
		"SetRole":      func() error { return env.chats.SetRole(ctx, owner.ID, chatID, bad, "admin") },
		"SetMemberPerms": func() error {
			return env.chats.SetMemberPerms(ctx, owner.ID, chatID, bad, []string{string(perms.CanManageAdmins)}, nil)
		},
		"TransferOwnership": func() error { return env.chats.TransferOwnership(ctx, owner.ID, chatID, bad) },
	} {
		if err := call(); !errors.Is(err, chats.ErrInvalid) {
			t.Errorf("%s with a malformed id: err = %v, want ErrInvalid", name, err)
		}
	}

	// A real id for a user who does not exist stays a 404, not a 400.
	missing := uuid.NewString()
	if _, err := env.chats.AddMembers(ctx, owner.ID, chatID, []string{missing}); !errors.Is(err, chats.ErrNotFound) {
		t.Errorf("AddMembers with an unknown id: err = %v, want ErrNotFound", err)
	}
}

// TestAdminCannotActOnAPeerAdmin is the anti-takeover property. If an admin
// could remove or demote another admin, two admins colliding over a group would
// have no principled resolution and no admin's seat would be durable.
//
// Both admins are first given can_manage_admins explicitly, because the
// permission is owner-only by default: without that grant the calls below would
// be refused by the missing permission rather than by the peer check, and the
// test would pass without ever reaching the rule it is about.
func TestAdminCannotActOnAPeerAdmin(t *testing.T) {
	env := infra(t)
	owner, admin1, admin2, member := env.newUser(t), env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, admin1.ID, admin2.ID, member.ID)
	env.setRole(t, chatID, owner.ID, admin1.ID, "admin")
	env.setRole(t, chatID, owner.ID, admin2.ID, "admin")
	env.setPerms(t, chatID, owner.ID, admin1.ID, []string{string(perms.CanManageAdmins)}, nil)
	env.setPerms(t, chatID, owner.ID, admin2.ID, []string{string(perms.CanManageAdmins)}, nil)

	if err := env.chats.RemoveMember(ctx, admin1.ID, chatID, admin2.ID); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("admin removing a peer admin: err = %v, want ErrForbidden", err)
	}
	if err := env.chats.SetRole(ctx, admin1.ID, chatID, admin2.ID, "member"); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("admin demoting a peer admin: err = %v, want ErrForbidden", err)
	}
	if err := env.chats.SetMemberPerms(ctx, admin1.ID, chatID, admin2.ID, nil, nil); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("admin rewriting a peer admin's overrides: err = %v, want ErrForbidden", err)
	}
	// The same admin can still act strictly downward, so the refusals above are
	// the rank rule and not a blanket denial.
	if err := env.chats.RemoveMember(ctx, admin1.ID, chatID, member.ID); err != nil {
		t.Errorf("admin removing a member: %v", err)
	}
}

// TestAdminCannotPromoteWithoutManageAdmins pins the delegation split: being
// able to add and remove people is not being able to hand out authority, so an
// ordinary admin cannot promote anyone.
func TestAdminCannotPromoteWithoutManageAdmins(t *testing.T) {
	env := infra(t)
	owner, admin, member := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, admin.ID, member.ID)
	env.setRole(t, chatID, owner.ID, admin.ID, "admin")

	if err := env.setRoleErr(chatID, admin.ID, member.ID, "admin"); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("admin promoting to admin: err = %v, want ErrForbidden", err)
	}
	// The owner can, and once one admin has been delegated the permission they
	// can too — but never up to their own rank.
	env.setRole(t, chatID, owner.ID, member.ID, "admin")
	env.setPerms(t, chatID, owner.ID, admin.ID, []string{string(perms.CanManageAdmins)}, nil)
	fresh := env.newUser(t)
	if _, err := env.chats.AddMembers(ctx, admin.ID, chatID, []string{fresh.ID}); err != nil {
		t.Fatalf("delegated admin adding a member: %v", err)
	}
	env.setRole(t, chatID, admin.ID, fresh.ID, "member")
	if err := env.setRoleErr(chatID, admin.ID, fresh.ID, "admin"); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("delegated admin minting a peer: err = %v, want ErrForbidden", err)
	}
}

// TestTheOwnerCannotBeRemovedOrDemoted is what keeps every group
// administrable. Without it a group can reach a state where nobody can promote,
// demote, edit or delete it, and the only remedy is a direct database write.
func TestTheOwnerCannotBeRemovedOrDemoted(t *testing.T) {
	env := infra(t)
	owner, admin := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, admin.ID)
	env.setRole(t, chatID, owner.ID, admin.ID, "admin")

	if err := env.chats.RemoveMember(ctx, admin.ID, chatID, owner.ID); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("admin removing the owner: err = %v, want ErrForbidden", err)
	}
	if err := env.chats.SetRole(ctx, admin.ID, chatID, owner.ID, "member"); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("admin demoting the owner: err = %v, want ErrForbidden", err)
	}
	// Nor can the owner walk away, which would orphan the group the same way.
	if err := env.chats.Leave(ctx, owner.ID, chatID); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("owner leaving: err = %v, want ErrForbidden", err)
	}
}

// TestTransferOwnershipKeepsExactlyOneOwner exercises the whole escape hatch:
// the group is handed over in one step and still has precisely one owner
// afterwards, with the previous owner demoted rather than removed.
func TestTransferOwnershipKeepsExactlyOneOwner(t *testing.T) {
	env := infra(t)
	owner, successor := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, successor.ID)

	if err := env.chats.TransferOwnership(ctx, owner.ID, chatID, successor.ID); err != nil {
		t.Fatalf("TransferOwnership: %v", err)
	}
	owners, err := env.db.CountOwners(ctx, chatID)
	if err != nil {
		t.Fatalf("CountOwners: %v", err)
	}
	if owners != 1 {
		t.Fatalf("owners after transfer = %d, want 1", owners)
	}
	role, err := env.db.GetMemberRole(ctx, chatID, successor.ID)
	if err != nil {
		t.Fatalf("GetMemberRole: %v", err)
	}
	if role != string(perms.RoleOwner) {
		t.Errorf("successor role = %q, want owner", role)
	}
	// The old owner is now an admin and can still leave, which is how a handover
	// is finished.
	role, err = env.db.GetMemberRole(ctx, chatID, owner.ID)
	if err != nil {
		t.Fatalf("GetMemberRole: %v", err)
	}
	if role != string(perms.RoleAdmin) {
		t.Errorf("previous owner role = %q, want admin", role)
	}

	// Only the current owner may transfer, and only to a member of the group.
	nonMember := env.newUser(t)
	if err := env.chats.TransferOwnership(ctx, successor.ID, chatID, nonMember.ID); !errors.Is(err, chats.ErrInvalid) {
		t.Errorf("transferring to a non-member: err = %v, want ErrInvalid", err)
	}
	// The previous owner is now an admin, so they no longer hold the one
	// permission the transfer is gated on.
	if err := env.chats.TransferOwnership(ctx, owner.ID, chatID, nonMember.ID); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("admin transferring ownership: err = %v, want ErrForbidden", err)
	}
	if err := env.chats.Leave(ctx, owner.ID, chatID); err != nil {
		t.Errorf("previous owner leaving: %v", err)
	}
}

// TestSetMemberPermsRejectsUnknownKeys is the test that gives perms.ParseKeys a
// production caller. An unrecognized key is refused at the boundary, because a
// stored typo would look like it applied while changing nobody's authority and
// the person who typed it would have no way to notice.
func TestSetMemberPermsRejectsUnknownKeys(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, member.ID)

	if err := env.chats.SetMemberPerms(ctx, owner.ID, chatID, member.ID,
		[]string{"can_teleport"}, nil); !errors.Is(err, chats.ErrInvalid) {
		t.Errorf("unknown grant key: err = %v, want ErrInvalid", err)
	}
	if err := env.chats.SetMemberPerms(ctx, owner.ID, chatID, member.ID,
		nil, []string{"can_post_typo"}); !errors.Is(err, chats.ErrInvalid) {
		t.Errorf("unknown revoke key: err = %v, want ErrInvalid", err)
	}
	// A valid key still works, and an empty pair clears the row entirely.
	env.setPerms(t, chatID, owner.ID, member.ID, []string{string(perms.CanPinMessages)}, nil)
	got, err := env.db.GetMemberPerms(ctx, chatID, member.ID)
	if err != nil {
		t.Fatalf("GetMemberPerms: %v", err)
	}
	if len(got.Grant) != 1 || got.Grant[0] != string(perms.CanPinMessages) {
		t.Errorf("grant = %v, want [can_pin_messages]", got.Grant)
	}
	env.setPerms(t, chatID, owner.ID, member.ID, nil, nil)
	cleared, err := env.db.GetMemberPerms(ctx, chatID, member.ID)
	if err != nil {
		t.Fatalf("GetMemberPerms: %v", err)
	}
	if len(cleared.Grant) != 0 || len(cleared.Revoke) != 0 {
		t.Errorf("cleared overrides = %v, want empty", cleared)
	}
}

// TestSetMemberPermsRefusesEscalation covers the anti-escalation rule: a granter
// can only hand out what they hold, so authority cannot be assembled by someone
// who does not already have all of it.
//
// The granter here is an admin who has been *delegated* can_manage_admins, which
// is the only way a non-owner can ever gain it. That makes the rule observable:
// this admin can now write overrides, but still cannot install can_delete_chat,
// which only an owner holds.
func TestSetMemberPermsRefusesEscalation(t *testing.T) {
	env := infra(t)
	owner, admin, member := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, admin.ID, member.ID)
	env.setRole(t, chatID, owner.ID, admin.ID, "admin")
	env.setPerms(t, chatID, owner.ID, admin.ID, []string{string(perms.CanManageAdmins)}, nil)

	// The delegated admin can act within what they hold...
	env.setPerms(t, chatID, admin.ID, member.ID, nil, []string{string(perms.CanPost)})
	permsRow, err := env.db.GetMemberPerms(ctx, chatID, member.ID)
	if err != nil {
		t.Fatalf("GetMemberPerms: %v", err)
	}
	if len(permsRow.Revoke) != 1 || permsRow.Revoke[0] != string(perms.CanPost) {
		t.Errorf("revoke = %v, want [can_post]", permsRow.Revoke)
	}
	// ...but can_delete_chat is owner-only, so handing it over is escalation and
	// is refused even though the granter may write overrides here.
	if err := env.chats.SetMemberPerms(ctx, admin.ID, chatID, member.ID,
		[]string{string(perms.CanDeleteChat)}, nil); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("delegated admin granting can_delete_chat: err = %v, want ErrForbidden", err)
	}
	// The same key the granter does hold is accepted.
	env.setPerms(t, chatID, admin.ID, member.ID, []string{string(perms.CanManageMembers)}, nil)
	permsRow, err = env.db.GetMemberPerms(ctx, chatID, member.ID)
	if err != nil {
		t.Fatalf("GetMemberPerms: %v", err)
	}
	if len(permsRow.Grant) != 1 || permsRow.Grant[0] != string(perms.CanManageMembers) {
		t.Errorf("grant = %v, want [can_manage_members]", permsRow.Grant)
	}
	// A key in both lists is a contradiction the client should never be able to
	// send; the read path would silently let revoke win, so it is refused.
	if err := env.chats.SetMemberPerms(ctx, owner.ID, chatID, member.ID,
		[]string{string(perms.CanPost)}, []string{string(perms.CanPost)}); !errors.Is(err, chats.ErrInvalid) {
		t.Errorf("contradictory override: err = %v, want ErrInvalid", err)
	}
}

// TestMemberCountNeverDrifts is the property the denormalized column exists to
// serve. It is maintained by increment inside the membership transaction, so it
// has to survive a sequence of adds, removals, leaves and a transfer.
func TestMemberCountNeverDrifts(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	users := make([]*store.User, 6)
	ids := make([]string, len(users))
	for i := range users {
		users[i] = env.newUser(t)
		ids[i] = users[i].ID
	}
	chatID := env.newGroup(t, "group", "Launch", owner.ID, ids...)

	assertCount := func(want int, when string) {
		t.Helper()
		chat, err := env.db.GetChat(ctx, chatID)
		if err != nil {
			t.Fatalf("GetChat: %v", err)
		}
		if chat.MemberCount != want {
			t.Errorf("member_count %s = %d, want %d", when, chat.MemberCount, want)
		}
		// The count must agree with the rows, not merely track the arithmetic.
		rows, err := env.db.ListMembers(ctx, chatID, 500, 0)
		if err != nil {
			t.Fatalf("ListMembers: %v", err)
		}
		if len(rows) != want {
			t.Errorf("member rows %s = %d, want %d", when, len(rows), want)
		}
	}
	assertCount(7, "after create")

	if _, err := env.chats.AddMembers(ctx, owner.ID, chatID, ids); err != nil {
		t.Fatalf("re-adding existing members: %v", err)
	}
	assertCount(7, "after re-adding everyone")

	fresh := env.newUser(t)
	if _, err := env.chats.AddMembers(ctx, owner.ID, chatID, []string{fresh.ID}); err != nil {
		t.Fatalf("AddMembers: %v", err)
	}
	assertCount(8, "after adding one")

	if err := env.chats.RemoveMember(ctx, owner.ID, chatID, fresh.ID); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	assertCount(7, "after removing one")

	if err := env.chats.Leave(ctx, users[0].ID, chatID); err != nil {
		t.Fatalf("Leave: %v", err)
	}
	assertCount(6, "after a member left")

	// A no-op removal must not decrement: the row was already gone.
	if err := env.chats.RemoveMember(ctx, owner.ID, chatID, users[0].ID); !errors.Is(err, chats.ErrNotFound) {
		t.Errorf("removing a non-member: err = %v, want ErrNotFound", err)
	}
	assertCount(6, "after removing a non-member")
}

// member_count is denormalized for every kind, not only groups, so a direct chat
// and Saved Messages must report their real size too — otherwise a client that
// trusts the column shows "0 members" for a 1:1.
func TestDirectAndSavedChatsReportMemberCount(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)

	directID := env.newDirect(t, a, b)
	direct, err := env.db.GetChat(ctx, directID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if direct.MemberCount != 2 {
		t.Errorf("direct member_count = %d, want 2", direct.MemberCount)
	}

	saved, err := env.chats.StartSaved(ctx, a.ID)
	if err != nil {
		t.Fatalf("StartSaved: %v", err)
	}
	savedChat, err := env.db.GetChat(ctx, saved.ID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if savedChat.MemberCount != 1 {
		t.Errorf("saved member_count = %d, want 1", savedChat.MemberCount)
	}
}

// TestUpdateGroupRequiresEditChat covers the metadata path, including that an
// omitted field is left alone so a client can PATCH one attribute.
func TestUpdateGroupRequiresEditChat(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "group", "Launch", owner.ID, member.ID)

	desc := "Roadmap and releases"
	if err := env.chats.UpdateGroup(ctx, member.ID, chatID, nil, &desc, nil, nil); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("member editing the group: err = %v, want ErrForbidden", err)
	}
	if err := env.chats.UpdateGroup(ctx, owner.ID, chatID, nil, &desc, nil, nil); err != nil {
		t.Fatalf("owner editing description: %v", err)
	}
	chat, err := env.db.GetChat(ctx, chatID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if chat.Description != desc {
		t.Errorf("description = %q, want %q", chat.Description, desc)
	}
	// The title was not in the request, so it must be untouched.
	if got := derefString(chat.Title); got != "Launch" {
		t.Errorf("title = %q, want Launch (unchanged)", got)
	}

	slow := 30
	if err := env.chats.UpdateGroup(ctx, owner.ID, chatID, nil, nil, nil, &slow); err != nil {
		t.Fatalf("setting slow mode: %v", err)
	}
	bad := -1
	if err := env.chats.UpdateGroup(ctx, owner.ID, chatID, nil, nil, nil, &bad); !errors.Is(err, chats.ErrInvalid) {
		t.Errorf("negative slow mode: err = %v, want ErrInvalid", err)
	}
	chat, err = env.db.GetChat(ctx, chatID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if chat.SlowModeSeconds != 30 {
		t.Errorf("slow_mode_seconds = %d, want 30", chat.SlowModeSeconds)
	}
}

// A channel is created through the same call as a group, and the read path
// already encodes that subscribers cannot post. This asserts the creation side
// agrees, since a channel that could be created but never posted to would be a
// silent dead end.
func TestChannelCreatesWithBroadcastDefaults(t *testing.T) {
	env := infra(t)
	owner, sub := env.newUser(t), env.newUser(t)
	chatID := env.newGroup(t, "channel", "Release notes", owner.ID, sub.ID)

	chat, err := env.db.GetChat(ctx, chatID)
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if chat.Kind != "channel" {
		t.Fatalf("kind = %q, want channel", chat.Kind)
	}
	subInfo, err := env.chats.Info(ctx, sub.ID, chatID, 0, 0)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if contains(subInfo.MyPermissions, string(perms.CanPost)) {
		t.Error("a channel subscriber was granted can_post without an explicit override")
	}
	ownerInfo, err := env.chats.Info(ctx, owner.ID, chatID, 0, 0)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !contains(ownerInfo.MyPermissions, string(perms.CanPost)) {
		t.Error("a channel owner cannot post")
	}
}

func contains(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// A member row carries the effective set, resolved exactly as the authorization
// path resolves it. Without it the permission editor would have to re-derive
// role defaults, the chat-kind floor, and the member's own overrides in
// TypeScript, and any drift would show up as a checkbox the server refuses.
func TestMemberListCarriesEffectivePermissions(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)

	group, err := env.chats.CreateGroup(ctx, owner.ID, chats.CreateGroupReq{
		Title:     "Perms",
		MemberIDs: []string{member.ID},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	info, err := env.chats.Info(ctx, owner.ID, group.ID, 0, 0)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	byUser := map[string]chats.MemberDTO{}
	for _, m := range info.Members {
		byUser[m.UserID] = m
	}

	memberRow, ok := byUser[member.ID]
	if !ok {
		t.Fatal("the member is missing from the info payload")
	}
	if memberRow.Role != string(perms.RoleMember) {
		t.Errorf("member role = %q, want member", memberRow.Role)
	}
	if memberRow.Permissions == nil {
		t.Error("member permissions are null, which a client cannot render as a list")
	}
	// A plain member manages nobody.
	for _, p := range memberRow.Permissions {
		if p == string(perms.CanManageMembers) || p == string(perms.CanEditChat) {
			t.Errorf("a plain member was granted %s", p)
		}
	}
	// The owner's own set is echoed too, and it is strictly larger.
	ownerRow, ok := byUser[owner.ID]
	if !ok {
		t.Fatal("the owner is missing from the info payload")
	}
	if len(ownerRow.Permissions) <= len(memberRow.Permissions) {
		t.Errorf("owner has %d permissions, member has %d; the owner should have more",
			len(ownerRow.Permissions), len(memberRow.Permissions))
	}
}

// A channel's posting floor is the reason the effective set is resolved rather
// than read off the role: a member granted can_post holds it even though the
// channel's rank floor would otherwise deny members.
func TestMemberPermissionsReflectChannelGrants(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)

	ch := env.channelWith(t, owner.ID, member.ID)
	if err := env.chats.SetMemberPerms(ctx, owner.ID, ch.ID, member.ID,
		[]string{string(perms.CanPost)}, nil); err != nil {
		t.Fatalf("SetMemberPerms: %v", err)
	}

	info, err := env.chats.Info(ctx, owner.ID, ch.ID, 0, 0)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	for _, m := range info.Members {
		if m.UserID != member.ID {
			continue
		}
		found := false
		for _, p := range m.Permissions {
			if p == string(perms.CanPost) {
				found = true
			}
		}
		if !found {
			t.Errorf("a granted can_post is missing from the member's effective set: %v", m.Permissions)
		}
		return
	}
	t.Fatal("the member is missing from the info payload")
}
