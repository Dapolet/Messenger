package perms

import (
	"slices"
	"testing"
)

// The role matrix is the base every other layer edits, so its invariants are
// asserted directly rather than inferred from Effective's output: a permission
// added to a member's defaults must show up in admin's and owner's sets (no
// accidental privilege split between ranks), and the two owner-only powers must
// never leak into admin's defaults (an admin account takeover must not be able
// to delete the group or hand out authority).
func TestRoleDefaultsFormAChain(t *testing.T) {
	member, admin, owner := Defaults(RoleMember), Defaults(RoleAdmin), Defaults(RoleOwner)
	for _, p := range All() {
		if !member.Has(p) {
			continue
		}
		if !admin.Has(p) {
			t.Errorf("member has %q but admin does not: defaults are not a chain", p)
		}
		if !owner.Has(p) {
			t.Errorf("member has %q but owner does not: defaults are not a chain", p)
		}
	}
	for _, p := range []Permission{CanDeleteChat, CanManageAdmins} {
		if admin.Has(p) {
			t.Errorf("admin defaults include owner-only %q", p)
		}
		if !owner.Has(p) {
			t.Errorf("owner defaults are missing %q", p)
		}
	}
}

// The owner is the ceiling: it holds every permission in the package, so an
// override row aimed at an owner cannot add authority that is not already the
// owner's, and there is no permission a grant could invent.
func TestOwnerHasEveryPermission(t *testing.T) {
	owner := Defaults(RoleOwner)
	for _, p := range All() {
		if !owner.Has(p) {
			t.Errorf("owner defaults are missing %q", p)
		}
	}
	// The same holds through Effective, whatever the overrides say.
	granted := Effective("group", RoleOwner, All(), nil)
	for _, p := range All() {
		if !granted.Has(p) {
			t.Errorf("owner is missing %q even with every grant applied", p)
		}
	}
}

func TestDefaults(t *testing.T) {
	tests := []struct {
		name string
		role Role
		want []Permission
		deny []Permission
	}{
		{
			name: "member posts edits and pins only",
			role: RoleMember,
			want: []Permission{CanPost, CanEditOwn, CanPinMessages},
			deny: []Permission{CanDeleteOthers, CanManageMembers, CanManageAdmins,
				CanEditChat, CanDeleteChat, CanManageInviteLinks, CanReviewJoinRequests},
		},
		{
			name: "admin moderates but cannot destroy or delegate",
			role: RoleAdmin,
			want: []Permission{CanPost, CanEditOwn, CanDeleteOthers, CanPinMessages,
				CanManageMembers, CanEditChat, CanManageInviteLinks, CanReviewJoinRequests},
			deny: []Permission{CanDeleteChat, CanManageAdmins},
		},
		{
			name: "unknown role falls back to member",
			role: Role("superuser"),
			want: []Permission{CanPost, CanEditOwn, CanPinMessages},
			deny: []Permission{CanDeleteChat, CanManageMembers, CanManageAdmins},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Defaults(tc.role)
			for _, p := range tc.want {
				if !got.Has(p) {
					t.Errorf("expected %q granted", p)
				}
			}
			for _, p := range tc.deny {
				if got.Has(p) {
					t.Errorf("expected %q denied", p)
				}
			}
		})
	}
}

// A channel is broadcast-only for ordinary members, but an explicit grant can
// re-enable posting — a chat with a small invited contributor audience is a real
// use case, and the override layer exists precisely so the kind rule is not the
// last word.
func TestChannelKindRestrictsPosting(t *testing.T) {
	tests := []struct {
		name  string
		kind  string
		role  Role
		grant []Permission
		want  bool
	}{
		{name: "channel member cannot post", kind: "channel", role: RoleMember, want: false},
		{name: "channel admin posts", kind: "channel", role: RoleAdmin, want: true},
		{name: "channel owner posts", kind: "channel", role: RoleOwner, want: true},
		{name: "channel member with grant posts", kind: "channel", role: RoleMember, grant: []Permission{CanPost}, want: true},
		{name: "group member posts", kind: "group", role: RoleMember, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Effective(tc.kind, tc.role, tc.grant, nil).Has(CanPost); got != tc.want {
				t.Errorf("CanPost = %v, want %v", got, tc.want)
			}
		})
	}
}

// A channel subscriber who may not post to the channel must still be able to
// take part in a discussion under one of its posts. Discussions used to be
// separate conversations, where the member's own CanPost applied; now that a
// reply is a message in the channel's own stream it would otherwise be measured
// against the admin-only channel floor and every subscriber would be silenced.
func TestChannelSubscriberCanCommentWithoutPosting(t *testing.T) {
	tests := []struct {
		name   string
		role   Role
		post   bool
		reply  bool
		revoke []Permission
	}{
		{name: "member comments but does not post", role: RoleMember, post: false, reply: true},
		{name: "admin posts and comments", role: RoleAdmin, post: true, reply: true},
		{name: "owner posts and comments", role: RoleOwner, post: true, reply: true},
		{name: "revoking can_comment silences the member", role: RoleMember, post: false, reply: false, revoke: []Permission{CanComment}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := Effective("channel", tc.role, nil, tc.revoke)
			if got := s.Has(CanPost); got != tc.post {
				t.Errorf("CanPost = %v, want %v", got, tc.post)
			}
			if got := s.Has(CanComment); got != tc.reply {
				t.Errorf("CanComment = %v, want %v", got, tc.reply)
			}
		})
	}
	// A grant also works, so an admin can open a discussion to someone the role
	// default would withhold it from.
	if !Effective("channel", RoleMember, []Permission{CanComment}, nil).Has(CanComment) {
		t.Error("channel member with granted CanComment should hold it")
	}
	// Direct chats and groups have no discussion surface, but the permission still
	// resolves for them so a per-member override row naming it is valid rather
	// than rejected as an unknown key.
	for _, kind := range []string{"direct", "group", "saved"} {
		if !Effective(kind, RoleMember, nil, nil).Has(CanComment) {
			t.Errorf("%s member should hold CanComment", kind)
		}
	}
}

// The kind rule is a rank floor on one permission, never a blanket removal.
func TestChannelRuleLeavesOtherPermissionsAlone(t *testing.T) {
	s := Effective("channel", RoleMember, nil, nil)
	for _, p := range []Permission{CanEditOwn, CanPinMessages} {
		if !s.Has(p) {
			t.Errorf("channel kind should not withhold %q from a member", p)
		}
	}
}

func TestRequiredRole(t *testing.T) {
	min, ok := RequiredRole("channel", CanPost)
	if !ok || min != RoleAdmin {
		t.Errorf("RequiredRole(channel, CanPost) = %q, %v; want admin, true", min, ok)
	}
	if _, ok := RequiredRole("channel", CanEditOwn); ok {
		t.Error("channel should not constrain CanEditOwn")
	}
	if _, ok := RequiredRole("group", CanPost); ok {
		t.Error("group should not constrain CanPost")
	}
	// An unknown kind constrains nothing, so a chat kind added later behaves as
	// an ordinary group until it declares its own rule.
	if _, ok := RequiredRole("saved", CanPost); ok {
		t.Error("an undeclared kind should constrain nothing")
	}
}

func TestRevokeBeatsGrant(t *testing.T) {
	s := Effective("group", RoleMember, []Permission{CanManageMembers}, []Permission{CanManageMembers})
	if s.Has(CanManageMembers) {
		t.Error("revoke must win over grant: an explicit denial is never overridden")
	}
	// A revoke also beats the role default, which is the point of storing it:
	// demoting a specific capability without changing someone's rank.
	admin := Effective("group", RoleAdmin, nil, []Permission{CanDeleteOthers})
	if admin.Has(CanDeleteOthers) {
		t.Error("revoke must beat the role default")
	}
	if !admin.Has(CanManageMembers) {
		t.Error("revoking one permission must not revoke the rest of the role")
	}
}

// Overrides arrive as text arrays from the DB, so Effective has to tolerate a
// key it does not recognize. Ignoring it is only safe because the write path
// rejects unknown keys; if that validation is ever bypassed, an unknown key
// must still not be able to widen authority.
func TestEffectiveIgnoresUnknownOverrideKeys(t *testing.T) {
	s := Effective("group", RoleMember, []Permission{"can_do_anything"}, []Permission{"can_post"})
	if s.Has(Permission("can_do_anything")) {
		t.Error("an unknown key must not appear in the resolved set")
	}
	if s.Has(CanPost) {
		t.Error("an unknown revoke key must not disturb the role default")
	}
}

func TestParseKeys(t *testing.T) {
	got, err := ParseKeys([]string{" can_post ", "can_delete_others", "can_post"})
	if err != nil {
		t.Fatalf("ParseKeys: %v", err)
	}
	want := []Permission{CanPost, CanDeleteOthers, CanPost}
	if !slices.Equal(got, want) {
		t.Errorf("ParseKeys = %v, want %v", got, want)
	}
	if _, err := ParseKeys([]string{"can_post", "can_levitate"}); err == nil {
		t.Error("expected an unknown key to be rejected, got nil error")
	}
}

func TestSetKeys(t *testing.T) {
	s := Effective("group", RoleAdmin, nil, nil)
	got := s.Keys()
	want := []string{
		"can_comment", "can_delete_others", "can_edit_chat", "can_edit_own",
		"can_manage_invite_links", "can_manage_members", "can_pin_messages",
		"can_post", "can_review_join_requests",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Keys = %v, want %v", got, want)
	}
	// Round-trips through the stored form unchanged, so an override row written
	// from Keys() resolves to the same set it came from.
	parsed, err := ParseKeys(got)
	if err != nil {
		t.Fatalf("ParseKeys(Keys()): %v", err)
	}
	if !slices.Equal(Effective("group", RoleAdmin, parsed, nil).Keys(), got) {
		t.Error("grant written from Keys() does not round-trip")
	}
}

func TestCanDeleteAndEdit(t *testing.T) {
	const me, them = "me", "them"
	tests := []struct {
		name     string
		role     Role
		revoke   []Permission
		sender   string
		canDel   bool
		canEdits bool
	}{
		{name: "member deletes own", role: RoleMember, sender: me, canDel: true, canEdits: true},
		{name: "member cannot delete other's", role: RoleMember, sender: them, canDel: false, canEdits: false},
		{name: "admin deletes other's", role: RoleAdmin, sender: them, canDel: true, canEdits: true},
		{name: "owner deletes other's", role: RoleOwner, sender: them, canDel: true, canEdits: true},
		{
			name: "admin with revoke cannot delete other's", role: RoleAdmin,
			revoke: []Permission{CanDeleteOthers}, sender: them,
		},
		{
			// Revoking moderation does not cost you your own messages: the
			// two checks are independent.
			name: "admin with revoke still deletes own", role: RoleAdmin,
			revoke: []Permission{CanDeleteOthers}, sender: me, canDel: true, canEdits: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := Effective("group", tc.role, nil, tc.revoke)
			if got := s.CanDelete(me, tc.sender); got != tc.canDel {
				t.Errorf("CanDelete = %v, want %v", got, tc.canDel)
			}
			if got := s.CanEdit(me, tc.sender); got != tc.canEdits {
				t.Errorf("CanEdit = %v, want %v", got, tc.canEdits)
			}
		})
	}
}

func TestRoleAtLeast(t *testing.T) {
	tests := []struct {
		role, min Role
		want      bool
	}{
		{RoleOwner, RoleOwner, true},
		{RoleOwner, RoleAdmin, true},
		{RoleOwner, RoleMember, true},
		{RoleAdmin, RoleOwner, false},
		{RoleAdmin, RoleAdmin, true},
		{RoleAdmin, RoleMember, true},
		{RoleMember, RoleAdmin, false},
		{RoleMember, RoleMember, true},
		{Role("ghost"), RoleMember, false},
		{RoleMember, Role("ghost"), false},
	}
	for _, tc := range tests {
		if got := tc.role.AtLeast(tc.min); got != tc.want {
			t.Errorf("%q.AtLeast(%q) = %v, want %v", tc.role, tc.min, got, tc.want)
		}
	}
}
