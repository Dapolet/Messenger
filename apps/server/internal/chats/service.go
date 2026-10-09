// Package chats implements conversation queries, 1:1 chat lifecycle, and the
// group/channel membership model (Phase 3).
package chats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"bloom/server/internal/audit"
	"bloom/server/internal/messages"
	"bloom/server/internal/perms"
	"bloom/server/internal/presence"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
	"bloom/server/internal/users"
)

var (
	ErrInvalid   = errors.New("chats: invalid input")
	ErrNotFound  = errors.New("chats: not found")
	ErrNotMember = errors.New("chats: user is not a member")
	// ErrForbidden means the caller is a member of the conversation but their
	// resolved permissions (or their rank relative to the target's) do not allow
	// the operation. It is only ever returned to someone who already knows the
	// chat exists; a non-member gets ErrNotMember so the response does not
	// confirm it.
	ErrForbidden = errors.New("chats: not permitted in this chat")
)

// Revoker drops a conversation from a user's live websocket sockets the moment
// their access to it ends.
//
// It is declared here and implemented by wsgateway.Gateway rather than depending
// on it directly, because the gateway already depends on this package: importing
// it back would be a cycle. The interface is what breaks it -- the gateway
// satisfies it structurally, so nothing here needs to know it exists.
type Revoker interface {
	// EvictChat revokes (userID, chatID). A blank userID revokes the chat from
	// every local socket, which is what a delete-for-everyone needs.
	EvictChat(userID, chatID string)
}

type Service struct {
	db       *store.DB
	users    *users.Service
	presence *presence.Service

	// revoker is set after construction by cmd/api, once the gateway exists. It is
	// optional: a nil revoker degrades revocation to the gateway's membership
	// reaper, which is slower but still correct.
	revoker Revoker

	// audit is the same kind of optional collaborator, and is set the same way.
	// The events it carries are the ones an operator reads after something has
	// already gone wrong, so a service constructed without one (a data-layer
	// test, the integration harness) simply writes no log rather than failing.
	audit audit.Recorder
}

func New(db *store.DB, users *users.Service, presence *presence.Service) *Service {
	return &Service{db: db, users: users, presence: presence}
}

// SetAuditor wires the audit recorder in after construction, on the same terms as
// SetRevoker: the dependency points one way, and a nil recorder is a working
// service that records nothing.
func (s *Service) SetAuditor(a audit.Recorder) { s.audit = a }

// SetRevoker wires the websocket gateway in after construction. Separating it
// from New keeps the dependency one-directional at wiring time and leaves tests
// that only need the data layer free to skip it.
func (s *Service) SetRevoker(r Revoker) { s.revoker = r }

// revoke tells the gateway that userID no longer has access to chatID, so live
// sockets stop being entitled to it immediately.
//
// This is a correctness step, not a courtesy. Fan-out authorises a delivery from
// the socket's cached chatIDs snapshot rather than querying the database per
// message, so without this a removed member keeps receiving the conversation
// until the gateway's reaper happens to run -- up to a full sweep interval of
// readable traffic after a moderator has kicked them.
//
// It is safe to call inline: the gateway drops entitlement from its in-memory
// snapshot synchronously and closes the sockets and notifies peer nodes
// afterwards, so the call costs a map delete and does not wait on the network.
func (s *Service) revoke(userID, chatID string) {
	if s.revoker == nil {
		return
	}
	s.revoker.EvictChat(userID, chatID)
}

// revokeChat tells the gateway a whole conversation is gone, so every local
// socket reading it loses access. A blank user id means "all of them".
func (s *Service) revokeChat(chatID string) {
	s.revoke("", chatID)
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
		return nil, fmt.Errorf("%w: cannot chat with yourself (use Saved Messages)", ErrInvalid)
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

// StartSaved get-or-creates the caller's Saved Messages chat and returns its
// DTO. Idempotent: repeat calls (e.g. from every device on launch) return the
// same conversation. The chat has no peer, so the DTO carries a nil Peer and
// clients fall back to the conversation title.
func (s *Service) StartSaved(ctx context.Context, uid string) (*DTO, error) {
	if _, _, err := s.db.GetOrCreateSaved(ctx, uid); err != nil {
		return nil, err
	}
	dto, err := s.saved(ctx, uid)
	if err != nil {
		return nil, err
	}
	return dto, nil
}

// List returns the full chat list ordered by activity (Saved Messages first,
// then pinned, then recency).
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

// saved finds the caller's saved row in the chat list. It goes through the
// list rather than a direct read so the DTO is built by the exact same code
// path as every other chat in the UI (and never carries a peer).
func (s *Service) saved(ctx context.Context, uid string) (*DTO, error) {
	rows, err := s.db.ListChats(ctx, uid)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].Kind == "saved" {
			return s.dtoFromRow(ctx, &rows[i])
		}
	}
	return nil, ErrNotFound
}

// dtoByID finds one chat in the caller's list and builds its DTO.
//
// Like byPeer and saved, it goes through the list rather than reading the
// conversation directly, so a group reaches the UI built by the exact same code
// path as a direct chat — the peer/LastMessage handling cannot differ between
// kinds just because a caller happened to enter through a different door.
func (s *Service) dtoByID(ctx context.Context, uid, chatID string) (*DTO, error) {
	rows, err := s.db.ListChats(ctx, uid)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].ID == chatID {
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
//
// Which rule applies depends on whether the conversation has an owner.
// CanDeleteChat is owner-only by design -- admins deliberately do not hold it,
// so a compromised admin cannot destroy a group -- and a direct chat has no
// owner at all, since both of its members are plain members.
//
// A group or channel therefore requires CanDeleteChat, which in practice means
// only the owner may delete it. That is the fix: access used to be gated on bare
// membership, so any member could destroy a group for everybody. The permission
// existed, perms_test asserted the owner was its ceiling, and nothing consulted
// it here.
//
// A direct chat instead treats membership as the whole rule. Requiring
// CanDeleteChat there would be requiring a permission nobody holds, which would
// make "delete this conversation for both of us" impossible and leave the
// endpoint dead.
func (s *Service) Delete(ctx context.Context, uid, chatID string) error {
	if _, err := s.Access(ctx, uid, chatID); err != nil {
		return err
	}
	chat, err := s.db.GetChat(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if chat.OwnerID != "" {
		if _, _, err := s.authorize(ctx, uid, chatID, perms.CanDeleteChat); err != nil {
			return err
		}
	}
	if _, err := s.db.DeleteConversation(ctx, chatID); err != nil {
		return err
	}
	// The conversation no longer exists for anybody, so every socket
	// reading it loses access at once. The rows are gone, so there is no
	// user left to enumerate -- a blank user id is how the gateway is told
	// "all local sockets for this chat".
	s.revokeChat(chatID)
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionChatDelete,
		TargetKind: audit.TargetChat,
		TargetID:   chatID,
		Detail:     map[string]any{"kind": chat.Kind},
	})
	return nil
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
