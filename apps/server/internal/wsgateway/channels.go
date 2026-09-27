package wsgateway

import "strings"

const (
	chatPrefix    = "events:chat:"
	userPrefix    = "events:user:"
	sessionPrefix = "events:session:"

	// controlPrefix carries node-to-node membership invalidations. Chat fan-out
	// is authorised from each socket's cached chatIDs snapshot, so a revocation
	// applied on one node has to invalidate the snapshots on every other node
	// too -- otherwise a removed member keeps reading the conversation from any
	// node but the one that processed the removal, until that node's reaper runs.
	//
	// It is a single global channel rather than one per chat on purpose: a node
	// would otherwise have to hold a subscription per (local socket x chat) and
	// a user joining a 200k-member chat would multiply the node's subscription
	// count. Revocations are rare, so every node seeing every revocation and
	// discarding the ones it has no socket for is far cheaper than the
	// subscription bookkeeping.
	controlPrefix = "control:membership:"
)

func chatChannel(chatID string) string { return chatPrefix + chatID }
func userChannel(userID string) string { return userPrefix + userID }
func sessionChannel(sid string) string { return sessionPrefix + sid }

// controlChannel is the single channel every node subscribes to at boot.
var controlChannel = controlPrefix

// ChannelKind classifies a fan-out subscription target.
type ChannelKind int

const (
	ChannelChat ChannelKind = iota
	ChannelUser
	ChannelSession

	// ChannelControl is a node-to-node membership revocation. It carries no
	// protobuf payload: receiving nodes act on it and drop it, so it never
	// reaches a socket.
	ChannelControl
)

// classifyChannel maps a Redis channel name back to its kind and targeted id.
func classifyChannel(ch string) (ChannelKind, string) {
	switch {
	case strings.HasPrefix(ch, chatPrefix):
		return ChannelChat, strings.TrimPrefix(ch, chatPrefix)
	case strings.HasPrefix(ch, userPrefix):
		return ChannelUser, strings.TrimPrefix(ch, userPrefix)
	case strings.HasPrefix(ch, sessionPrefix):
		return ChannelSession, strings.TrimPrefix(ch, sessionPrefix)
	case strings.HasPrefix(ch, controlPrefix):
		return ChannelControl, ""
	}
	return ChannelChat, ch
}

// revocation is the payload of a controlPrefix message: a chat whose membership
// changed, plus the user it changed for.
//
// An empty UserID means the whole chat is gone (delete-for-everyone), and every
// local socket reading it must be closed. A set UserID means one member lost
// access, and only that user's sockets are affected.
type revocation struct {
	ChatID string `json:"chat_id"`
	UserID string `json:"user_id,omitempty"`
}
