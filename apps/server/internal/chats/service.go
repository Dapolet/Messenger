// Package chats implements conversation queries and 1:1 chat lifecycle for
// Phase 1 (direct chats plus the chat-list/dialog primitives used by the UI).
package chats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"morse/server/internal/messages"
	"morse/server/internal/presence"
	"morse/server/internal/rpc"
	"morse/server/internal/store"
	"morse/server/internal/users"
)

var (
	ErrInvalid   = errors.New("chats: invalid input")
	ErrNotFound  = errors.New("chats: not found")
	ErrNotMember = errors.New("chats: user is not a member")
)

type Service struct {
	db       *store.DB
	users    *users.Service
	presence *presence.Service
}

func New(db *store.DB, users *users.Service, presence *presence.Service) *Service {
	return &Service{db: db, users: users, presence: presence}
}

// DTO is the chat-list ("dialogs") wire shape returned by REST. Peer and
// LastMessage are already protojson-encoded so the client decodes them into
// its protobuf-es message types without a mapper.
type DTO struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	Title         *string         `json:"title,omitempty"`
	Peer          json.RawMessage `json:"peer,omitempty"`
	LastSeq       uint64          `json:"last_seq"`
	LastMessage   json.RawMessage `json:"last_message,omitempty"`
	LastMessageAt time.Time       `json:"last_message_at"`
	UnreadCount   uint64          `json:"unread_count"`
	DeliveredSeq  uint64          `json:"delivered_seq"`
	ReadSeq       uint64          `json:"read_seq"`
	IsPinned      bool            `json:"is_pinned"`
	IsArchived    bool            `json:"is_archived"`
	MutedUntil    *time.Time      `json:"muted_until,omitempty"`
	Draft         string          `json:"draft,omitempty"`
}

// StartDirect get-or-creates a 1:1 chat and returns its DTO for the caller.
func (s *Service) StartDirect(ctx context.Context, uid, peerID string) (*DTO, error) {
	if uid == peerID {
		return nil, fmt.Errorf("%w: cannot chat with yourself in Phase 1 (use Saved Messages)", ErrInvalid)
	}
	if _, err := s.users.Get(ctx, peerID); err != nil {
		if errors.Is(err, users.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if _, _, err := s.db.GetOrCreateDirect(ctx, uid, peerID); err != nil {
		return nil, err
	}
	dto, err := s.byPeer(ctx, uid, peerID)
	if err != nil {
		return nil, err
	}
	return dto, nil
}

// List returns the full chat list ordered by activity (pinned first).
func (s *Service) List(ctx context.Context, uid string) ([]DTO, error) {
	rows, err := s.db.ListChats(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]DTO, 0, len(rows))
	for i := range rows {
		dto, err := s.dtoFromRow(ctx, &rows[i])
		if err != nil {
			return nil, err
		}
		out = append(out, *dto)
	}
	return out, nil
}

// Access asserts membership and returns the conversation (or ErrNotMember).
func (s *Service) Access(ctx context.Context, uid, chatID string) (*store.Chat, error) {
	ok, err := s.db.IsMember(ctx, uid, chatID)
	if err != nil {
		slog.Warn("access: ismember failed", "err", err, "uid", uid, "chat", chatID)
		return nil, err
	}
	if !ok {
		return nil, ErrNotMember
	}
	c, err := s.db.GetChat(ctx, chatID)
	if err != nil {
		slog.Warn("access: getchat failed", "err", err, "chat", chatID)
	}
	return c, err
}

func (s *Service) byPeer(ctx context.Context, uid, peerID string) (*DTO, error) {
	rows, err := s.db.ListChats(ctx, uid)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].PeerID != nil && *rows[i].PeerID == peerID {
			return s.dtoFromRow(ctx, &rows[i])
		}
	}
	return nil, ErrNotFound
}

func (s *Service) dtoFromRow(ctx context.Context, r *store.ChatListRow) (*DTO, error) {
	dto := &DTO{
		ID:            r.ID,
		Kind:          r.Kind,
		Title:         r.Title,
		LastSeq:       uint64(r.LastSeq),
		LastMessageAt: r.LastMessageAt,
		ReadSeq:       uint64(r.LastReadSeq),
		DeliveredSeq:  uint64(r.LastDeliveredSeq),
		IsPinned:      r.IsPinned,
		IsArchived:    r.IsArchived,
		MutedUntil:    r.MutedUntil,
		Draft:         r.Draft,
	}
	if r.LastSeq > r.LastReadSeq {
		dto.UnreadCount = uint64(r.LastSeq - r.LastReadSeq)
	}
	if m := lastMessageProto(r); m != nil {
		if b, err := protojson.Marshal(m); err == nil {
			dto.LastMessage = b
		}
	}
	if r.PeerID != nil {
		peer := &store.User{
			ID:           *r.PeerID,
			Username:     deref(r.PeerUsername),
			DisplayName:  deref(r.PeerDisplayName),
			Bio:          deref(r.PeerBio),
			AvatarFileID: deref(r.PeerAvatar),
		}
		p := users.ToProto(peer, false)
		if dto.Kind == "direct" {
			p.Presence = s.visiblePresence(ctx, peer, r.PeerID)
		}
		if b, err := protojson.Marshal(p); err == nil {
			dto.Peer = b
		}
	}
	return dto, nil
}

// visiblePresence folds the peer's last-seen privacy setting into presence.
func (s *Service) visiblePresence(ctx context.Context, peer *store.User, peerID *string) *rpc.Presence {
	if peerID == nil {
		return nil
	}
	st, err := s.presence.Get(ctx, *peerID)
	if err != nil {
		return nil
	}
	privacy := Privacy(peer)
	out := &rpc.Presence{Online: st.Online}
	lastSeenMs := st.LastSeenAt
	switch privacy {
	case "everyone", "contacts":
		out.LastSeenAt = uint64(lastSeenMs)
	default: // "nobody": hide last-seen entirely, still expose online state
	}
	return out
}

// Privacy parses the user's last_seen privacy preference.
func Privacy(u *store.User) string {
	if len(u.Privacy) == 0 {
		return "everyone"
	}
	var p map[string]any
	if err := json.Unmarshal(u.Privacy, &p); err != nil {
		return "everyone"
	}
	if v, ok := p["last_seen"].(string); ok {
		return v
	}
	return "everyone"
}

// Pin / Archive / Mute modify the caller's per-chat flags.
func (s *Service) Pin(ctx context.Context, uid, chatID string, pinned bool) error {
	return s.withAccess(ctx, uid, chatID, func() error {
		return s.db.PinChat(ctx, uid, chatID, pinned)
	})
}

func (s *Service) Archive(ctx context.Context, uid, chatID string, archived bool) error {
	return s.withAccess(ctx, uid, chatID, func() error {
		return s.db.ArchiveChat(ctx, uid, chatID, archived)
	})
}

func (s *Service) Mute(ctx context.Context, uid, chatID string, until *time.Time) error {
	return s.withAccess(ctx, uid, chatID, func() error {
		return s.db.MuteChat(ctx, uid, chatID, until)
	})
}

// Delete removes the conversation for every member ("delete for everyone").
// Access is gated on the caller being a current member.
func (s *Service) Delete(ctx context.Context, uid, chatID string) error {
	return s.withAccess(ctx, uid, chatID, func() error {
		_, err := s.db.DeleteConversation(ctx, chatID)
		return err
	})
}

// SaveDraft persists the caller's draft for a conversation; empty clears it.
func (s *Service) SaveDraft(ctx context.Context, uid, chatID, draft string) error {
	if len(draft) > 4096 {
		return ErrInvalid
	}
	return s.withAccess(ctx, uid, chatID, func() error {
		return s.db.SetDraft(ctx, uid, chatID, draft)
	})
}

func (s *Service) withAccess(ctx context.Context, uid, chatID string, fn func() error) error {
	if _, err := s.Access(ctx, uid, chatID); err != nil {
		return err
	}
	return fn()
}

// lastMessageProto rebuilds the wire message from the denormalized list row.
func lastMessageProto(r *store.ChatListRow) *rpc.Message {
	if r.LastMsgID == nil || r.LastMsgSeq == nil || r.LastMsgSenderID == nil {
		return nil
	}
	m := &store.MessageRow{
		ID:              *r.LastMsgID,
		ConversationID:  r.ID,
		Seq:             *r.LastMsgSeq,
		SenderID:        deref(r.LastMsgSenderID),
		ClientMessageID: deref(r.LastMsgClientMsgID),
		Kind:            "text",
		Content:         r.LastMsgContent,
	}
	if r.LastMsgCreatedAt != nil {
		m.CreatedAt = *r.LastMsgCreatedAt
	}
	if r.LastMsgDeletedAt != nil {
		m.DeletedAt = r.LastMsgDeletedAt
	}
	return messages.Proto(m)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
