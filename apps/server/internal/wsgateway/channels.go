package wsgateway

import "strings"

const (
	chatPrefix    = "events:chat:"
	userPrefix    = "events:user:"
	sessionPrefix = "events:session:"
)

func chatChannel(chatID string) string { return chatPrefix + chatID }
func userChannel(userID string) string { return userPrefix + userID }
func sessionChannel(sid string) string { return sessionPrefix + sid }

func trimChannel(ch string) string {
	for _, p := range []string{chatPrefix, userPrefix, sessionPrefix} {
		if strings.HasPrefix(ch, p) {
			return strings.TrimPrefix(ch, p)
		}
	}
	return ch
}

// ChannelKind classifies a fan-out subscription target.
type ChannelKind int

const (
	ChannelChat ChannelKind = iota
	ChannelUser
	ChannelSession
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
	}
	return ChannelChat, ch
}

// fanoutMessage is a decoded unit delivered from Redis pub/sub to local sockets.
type fanoutMessage struct {
	payload []byte
	kind    ChannelKind
	id      string
}
