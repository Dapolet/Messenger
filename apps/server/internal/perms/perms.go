// Package perms resolves what a member of a conversation is allowed to do.
//
// It is deliberately pure: no DB, no clock, no config. Everything it needs
// (kind, role, and the member's sparse grant/revoke overrides) is passed in, so
// the authorization rules are unit-testable without a database and cannot
// quietly grow a hidden dependency on conversation state.
//
// The model has three layers, applied in this order:
//
//  1. the role's default set (owner ⊃ admin ⊃ member),
//  2. the conversation kind's structural restrictions (a channel is
//     broadcast-only for ordinary members),
//  3. the member's explicit grant/revoke overrides, where revoke always wins.
//
// Step 3 comes last so an explicit denial is never overridden by a role default
// or a kind rule, and a grant can re-enable something the role default withheld.
package perms

import (
	"fmt"
	"sort"
	"strings"
)

// Role is a member's rank in a conversation. It matches the values admitted by
// conversation_members.role.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// Valid reports whether r is a role the package knows how to resolve. An
// unknown role resolves to the member defaults rather than to nil authority:
// a corrupted role must not lock the owner out of their own group, and must not
// grant anything either.
func (r Role) Valid() bool {
	_, ok := roleRank[r]
	return ok
}

// roleRank orders roles for "is this actor at least this rank" checks. The
// ordering is only meaningful between known roles.
var roleRank = map[Role]int{
	RoleMember: 0,
	RoleAdmin:  1,
	RoleOwner:  2,
}

// AtLeast reports whether r is the same rank as or higher than min.
func (r Role) AtLeast(min Role) bool {
	ri, ok := roleRank[r]
	if !ok {
		return false
	}
	mi, ok := roleRank[min]
	if !ok {
		return false
	}
	return ri >= mi
}

// Permission is one thing a member may do in a conversation. The string values
// are the wire form: they are what conversation_member_permissions.grant_perms
// / .revoke_perms store, so renaming one is a data migration, not a refactor.
type Permission string

const (
	// CanPost sends messages to the conversation.
	CanPost Permission = "can_post"
	// CanComment replies inside a post's discussion. Distinct from CanPost
	// because a channel is a broadcast surface: an ordinary member may not post
	// to the channel itself but may always take part in the discussion under one
	// of its posts. Folding this into CanPost would mean either locking members
	// out of discussions entirely or opening the channel to them, and both
	// defeat the channel kind.
	CanComment Permission = "can_comment"
	// CanEditOwn edits or deletes the caller's own messages.
	CanEditOwn Permission = "can_edit_own"
	// CanDeleteOthers deletes or edits any member's messages.
	CanDeleteOthers Permission = "can_delete_others"
	// CanPinMessages sets and clears the conversation's single pin.
	CanPinMessages Permission = "can_pin_messages"
	// CanManageMembers invites, removes, promotes, demotes and mutes members.
	CanManageMembers Permission = "can_manage_members"
	// CanManageAdmins grants and revokes per-member permissions and changes
	// roles. Distinct from CanManageMembers so an admin can be given the
	// ability to add or remove people without the ability to hand out
	// authority.
	CanManageAdmins Permission = "can_manage_admins"
	// CanEditChat changes the chat's title, description, avatar and settings
	// including slow mode.
	CanEditChat Permission = "can_edit_chat"
	// CanDeleteChat deletes the conversation for every member.
	CanDeleteChat Permission = "can_delete_chat"
	// CanManageInviteLinks creates and revokes invite links.
	CanManageInviteLinks Permission = "can_manage_invite_links"
	// CanReviewJoinRequests approves or rejects applicants.
	CanReviewJoinRequests Permission = "can_review_join_requests"
)

// All lists every permission in a stable order. Callers that need to enumerate
// the permission space (validation, the admin UI, a per-chat permission map)
// use this rather than ranging over a map, so their output does not shuffle.
func All() []Permission {
	return []Permission{
		CanPost, CanComment, CanEditOwn, CanDeleteOthers, CanPinMessages,
		CanManageMembers, CanManageAdmins, CanEditChat, CanDeleteChat,
		CanManageInviteLinks, CanReviewJoinRequests,
	}
}

// known indexes All by string form for validation.
var known = func() map[string]Permission {
	m := make(map[string]Permission, len(All()))
	for _, p := range All() {
		m[string(p)] = p
	}
	return m
}()

// ParseKeys converts stored key strings into permissions, rejecting anything
// unrecognized.
//
// Unknown keys are an error rather than a silent no-op because a typo in an
// override row would otherwise look like it applied while widening or narrowing
// nobody's authority, and the person who made the typo has no way to notice.
func ParseKeys(keys []string) ([]Permission, error) {
	out := make([]Permission, 0, len(keys))
	for _, k := range keys {
		p, ok := known[strings.TrimSpace(k)]
		if !ok {
			return nil, fmt.Errorf("perms: unknown permission %q", k)
		}
		out = append(out, p)
	}
	return out, nil
}

// Set is a resolved set of permissions with O(1) membership tests. The zero
// value is not usable; call Effective.
type Set map[Permission]bool

// Has reports whether p is granted.
func (s Set) Has(p Permission) bool { return s[p] }

// Keys returns the granted permissions as strings, sorted, for storage and for
// wire payloads.
func (s Set) Keys() []string {
	out := make([]string, 0, len(s))
	for p, on := range s {
		if on {
			out = append(out, string(p))
		}
	}
	sort.Strings(out)
	return out
}

// roleDefaults is the baseline authority of each rank. It is a strict chain:
// every permission an admin has, an owner has too, and a member's set is a
// subset of an admin's.
//
// Members get no management permissions at all — an unprivileged group member
// can post, edit their own messages and pin, and nothing else. Admins get
// everything except the two owner-only powers (deleting the chat, handing out
// authority), so those cannot be delegated by accident and a compromised admin
// account cannot destroy the group.
var roleDefaults = map[Role][]Permission{
	RoleMember: {
		CanPost, CanComment, CanEditOwn, CanPinMessages,
	},
	RoleAdmin: {
		CanPost, CanComment, CanEditOwn, CanDeleteOthers, CanPinMessages,
		CanManageMembers, CanManageInviteLinks, CanReviewJoinRequests, CanEditChat,
	},
	RoleOwner: {
		CanPost, CanComment, CanEditOwn, CanDeleteOthers, CanPinMessages,
		CanManageMembers, CanManageAdmins, CanEditChat, CanDeleteChat,
		CanManageInviteLinks, CanReviewJoinRequests,
	},
}

// Defaults returns the baseline set for a role, before kind restrictions and
// overrides. Useful for showing an admin what a role can do.
func Defaults(r Role) Set {
	perms, ok := roleDefaults[r]
	if !ok {
		// An unrecognized role is treated as the least-privileged one. The
		// caller still has to be a member to reach Effective at all.
		perms = roleDefaults[RoleMember]
	}
	return toSet(perms)
}

func toSet(perms []Permission) Set {
	s := make(Set, len(perms))
	for _, p := range perms {
		s[p] = true
	}
	return s
}

// kindMinRole is the structural rule the conversation kind imposes: a map from
// permission to the lowest rank that holds it there. A permission absent from
// the kind's map is unconstrained.
//
// A channel is a broadcast surface: subscribers read, and only admins and
// owners publish to it. Subscribers still take part in discussions, but through
// CanComment rather than CanPost — replies under a post are ordinary messages
// in the channel's own stream, so if they rode on CanPost the channel floor would
// silence them and if they were exempted the channel would stop being
// broadcast. CanComment is deliberately absent from this map: every rank may
// hold it in a channel, which is what makes a channel discussion open to the
// subscribers it was built for.
//
// The rule is expressed as a rank floor rather than a removal so it composes
// with the override layer in the obvious direction: a member is withheld
// CanPost, an explicit grant re-enables it, and a revoke still wins. Encoding it
// as a blanket removal would have silently blocked the grant case too.
var kindMinRole = map[string]map[Permission]Role{
	"channel": {CanPost: RoleAdmin},
}

// RequiredRole returns the lowest rank that holds p in kind, and whether kind
// constrains p at all. Callers building a UI use it to explain a permission the
// viewer does not have, which is different from a permission that was revoked.
func RequiredRole(kind string, p Permission) (Role, bool) {
	min, ok := kindMinRole[kind][p]
	return min, ok
}

// Effective resolves the permission set of one member.
//
// grant and revoke are the member's stored overrides, already read from
// conversation_member_permissions. They are applied last, revoke last of all,
// so an explicit denial always wins and a grant can re-enable a permission the
// role default or the conversation kind withheld. An override naming an
// unknown key is ignored here — the write path validates and rejects those
// (see ParseKeys), so a bad row can only come from outside the service and
// must not be able to widen authority.
func Effective(kind string, r Role, grant, revoke []Permission) Set {
	s := Defaults(r)
	for p, minRole := range kindMinRole[kind] {
		if !r.AtLeast(minRole) {
			delete(s, p)
		}
	}
	for _, p := range grant {
		if _, ok := known[string(p)]; ok {
			s[p] = true
		}
	}
	for _, p := range revoke {
		if _, ok := known[string(p)]; ok {
			delete(s, p)
		}
	}
	return s
}

// EffectiveFromKeys is Effective for override rows as they come out of the DB,
// where they are text arrays.
//
// Unknown keys are dropped rather than reported. This is the read path, and a
// row with a stale key must degrade to "no override for that permission" rather
// than deny the member everything: a permission that silently stopped applying
// is a bug someone can see in a diff, whereas a member locked out of their own
// group because of an unrecognized string is not. The write path still rejects
// unknown keys outright (see ParseKeys), so rows like this should not exist.
func EffectiveFromKeys(kind string, r Role, grant, revoke []string) Set {
	return Effective(kind, r, knownKeys(grant), knownKeys(revoke))
}

func knownKeys(keys []string) []Permission {
	out := make([]Permission, 0, len(keys))
	for _, k := range keys {
		if p, ok := known[strings.TrimSpace(k)]; ok {
			out = append(out, p)
		}
	}
	return out
}

// CanDelete reports whether the resolved set allows deleting msgSenderID's
// message on behalf of actorID. Own messages are covered by CanEditOwn, which
// every role with any authority at all already holds; the separate
// CanDeleteOthers check only applies to someone else's message.
//
// It exists so the call site reads as the rule it is enforcing: the common
// case (your own message) is not "you happen to be an admin".
func (s Set) CanDelete(actorID, msgSenderID string) bool {
	if actorID == msgSenderID {
		return s.Has(CanEditOwn)
	}
	return s.Has(CanDeleteOthers)
}

// CanEdit is CanDelete for the edit path. Edit and delete share CanEditOwn /
// CanDeleteOthers: a moderator who can remove a message can correct it, and
// splitting them would only create a permission nobody has a reason to grant.
func (s Set) CanEdit(actorID, msgSenderID string) bool {
	return s.CanDelete(actorID, msgSenderID)
}
