// Package audit records and reads the security-relevant event log.
//
// The store has always been able to write a row and has never been able to read
// one back, and the five call sites that existed all lived in auth. This package
// is the seam that fixes both halves: a closed set of actions (actions.go) so the
// metric label is bounded, a Recorder interface so the packages that mutate state
// depend on one method rather than on a database, and a read path (query.go) that
// an operator can actually page through.
package audit

// Action names one auditable event. The string values are what the action column
// stores and what the read filter matches on, so they are part of the data
// contract: renaming one orphans the rows already written under it.
//
// The set is closed on purpose. The action column is untyped text, which means a
// string built at a call site from a request parameter would be a Prometheus
// label with no upper bound -- one bug, and the metric is permanently expensive
// to store. Every value below is a constant, and the label is derived from the
// constant rather than from whatever arrived.
type Action string

const (
	// Auth and sessions.
	ActionLogin         Action = "auth.login"
	ActionRefresh       Action = "auth.refresh"
	ActionRefreshReuse  Action = "auth.refresh.reuse"
	ActionCodeRequested Action = "auth.code.requested"
	ActionCodeFailed    Action = "auth.code.failed"
	ActionSessionRevoke Action = "session.revoke"
	ActionSessionLogout Action = "session.logout"

	// Conversation lifecycle and membership.
	ActionChatCreate        Action = "chat.create"
	ActionChatDelete        Action = "chat.delete"
	ActionMembersAdd        Action = "chat.members.add"
	ActionMembersRemove     Action = "chat.members.remove"
	ActionMemberRole        Action = "chat.members.role"
	ActionMemberPerms       Action = "chat.members.perms"
	ActionOwnershipTransfer Action = "chat.ownership.transfer"
	ActionInviteCreate      Action = "chat.invite.create"
	ActionInviteRevoke      Action = "chat.invite.revoke"
	ActionJoinRequestDecide Action = "chat.join_request.decide"
	ActionDiscussionsSet    Action = "chat.discussions.set"

	// Content moderation.
	ActionMessageDeleteForEveryone Action = "message.delete_for_everyone"

	// Profile and notifications.
	ActionUserProfileUpdate Action = "user.profile.update"

	// Bots. Registration, credential rotation and deletion are the events an
	// operator asks about after something unexpected reaches a chat, and the
	// webhook ingress is recorded because an unauthenticated public route that
	// can make the server speak is worth a line of its own. The webhook *secret*
	// is never recorded; the URL is, which adds no exposure over a column that
	// already stores it verbatim.
	ActionBotCreate         Action = "bot.create"
	ActionBotTokenRotate    Action = "bot.token.rotate"
	ActionBotDelete         Action = "bot.delete"
	ActionBotWebhookSet     Action = "bot.webhook.set"
	ActionBotWebhookCall    Action = "bot.webhook.call"
	ActionBotCallback       Action = "bot.callback"
	ActionBotAddToChat      Action = "bot.chat.add"
	ActionBotRemoveFromChat Action = "bot.chat.remove"
	ActionPushSubscribe     Action = "push.subscribe"
	ActionPushUnsubscribe   Action = "push.unsubscribe"
)

// AllActions lists every action the system can emit, in a stable order.
//
// It exists so the metric guard and the filter validation have one source of
// truth: a caller passing action= to the read endpoint is checked against this,
// and a test asserts it stays free of duplicates so two constants cannot collapse
// into one label.
func AllActions() []Action {
	return []Action{
		ActionLogin, ActionRefresh, ActionRefreshReuse, ActionCodeRequested,
		ActionCodeFailed, ActionSessionRevoke, ActionSessionLogout,
		ActionChatCreate, ActionChatDelete, ActionMembersAdd, ActionMembersRemove,
		ActionMemberRole, ActionMemberPerms, ActionOwnershipTransfer,
		ActionInviteCreate, ActionInviteRevoke, ActionJoinRequestDecide,
		ActionDiscussionsSet, ActionMessageDeleteForEveryone,
		ActionUserProfileUpdate, ActionPushSubscribe, ActionPushUnsubscribe,
		ActionBotCreate, ActionBotTokenRotate, ActionBotDelete, ActionBotWebhookSet,
		ActionBotWebhookCall, ActionBotCallback, ActionBotAddToChat,
		ActionBotRemoveFromChat,
	}
}

var knownActions = func() map[Action]bool {
	m := make(map[Action]bool, len(AllActions()))
	for _, a := range AllActions() {
		m[a] = true
	}
	return m
}()

// IsKnown reports whether a is one of the declared actions. A false here means
// the caller built the string by hand, which is the case the metric guard exists
// to contain.
func (a Action) IsKnown() bool { return knownActions[a] }

// TargetKind names the sort of thing an event is about, so a filter can ask
// "everything that happened to chats" without knowing every action's subject
// vocabulary. Like Action these are constants, but unlike Action they are a
// property of each row rather than of a metric label, so an unrecognized value
// costs a row and not a series.
type TargetKind string

const (
	TargetChat    TargetKind = "chat"
	TargetUser    TargetKind = "user"
	TargetMessage TargetKind = "message"
	TargetInvite  TargetKind = "invite_link"
	TargetSession TargetKind = "session"
	TargetPush    TargetKind = "push_endpoint"
	TargetSignIn  TargetKind = "auth_destination"
	TargetBot     TargetKind = "bot"
)
