// Package messages implements the realtime message pipeline: validated sends
// through the transactional per-chat sequence allocator, edits, soft deletes,
// read/delivered receipts, pagination and difference sync. Wire (proto) types
// are converted here so callers never touch the DB row shape.
package messages

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"

	"morse/server/internal/observability"
	"morse/server/internal/rpc"
	"morse/server/internal/store"
)

const (
	maxTextLen      = 4096
	maxCaptionLen   = 1024
	maxTextEntities = 1000
)

var (
	ErrInvalid  = errors.New("messages: invalid input")
	ErrNotFound = errors.New("messages: not found")
	ErrNotOwned = errors.New("messages: can only edit/delete own messages")
)

// MediaResolver resolves a file reference to its authoritative wire form. The
// files service implements it (ownership validated, metadata read from the
// DB rather than trusted from the client).
type MediaResolver interface {
	Resolve(ctx context.Context, ownerID, fileID string) (*rpc.File, error)
}

type Service struct {
	db      *store.DB
	metrics *observability.Metrics
	files   MediaResolver
}

func New(db *store.DB, metrics *observability.Metrics, files MediaResolver) *Service {
	return &Service{db: db, metrics: metrics, files: files}
}

// Send persists a message and returns created=false when the supplied
// client_message_id was already accepted (idempotent retry).
func (s *Service) Send(ctx context.Context, senderID string, req *rpc.SendMessage) (*rpc.Message, bool, error) {
	if req.GetConversationId() == "" {
		return nil, false, fmt.Errorf("%w: conversation_id required", ErrInvalid)
	}
	if req.ClientMessageId == "" {
		return nil, false, fmt.Errorf("%w: client_message_id required", ErrInvalid)
	}
	if _, err := uuid.Parse(req.ClientMessageId); err != nil {
		return nil, false, fmt.Errorf("%w: malformed client_message_id", ErrInvalid)
	}
	contentBytes, kind, err := s.resolveContent(ctx, senderID, req.GetContent())
	if err != nil {
		return nil, false, err
	}
	var replyPtr *int64
	if req.ReplyToSeq != nil {
		v := int64(*req.ReplyToSeq)
		replyPtr = &v
	}

	var created bool
	var row *store.MessageRow
	err = s.db.WithTx(ctx, func(tx pgx.Tx) error {
		c, r, err := s.db.InsertMessageTx(ctx, tx,
			req.ConversationId, senderID, req.ClientMessageId, kind, contentBytes, replyPtr, nil)
		created, row = c, r
		return err
	})
	if err != nil {
		return nil, false, err
	}
	if created {
		s.metrics.MessagesSent.Inc()
	}
	return Proto(row), created, nil
}

// Forward copies an existing message into another conversation. The copy keeps
// the source's kind and content verbatim and carries a forwarded_from marker
// pointing back at the original. Like Send, it is idempotent on the client's
// client_message_id and returns created=false on a retry.
func (s *Service) Forward(ctx context.Context, senderID string, req *rpc.ForwardMessage) (*rpc.Message, bool, error) {
	if req.GetConversationId() == "" || req.GetSourceConversationId() == "" {
		return nil, false, fmt.Errorf("%w: conversation required", ErrInvalid)
	}
	if req.GetSourceMessageId() == "" {
		return nil, false, fmt.Errorf("%w: source message required", ErrInvalid)
	}
	if req.ClientMessageId == "" {
		return nil, false, fmt.Errorf("%w: client_message_id required", ErrInvalid)
	}
	if _, err := uuid.Parse(req.ClientMessageId); err != nil {
		return nil, false, fmt.Errorf("%w: malformed client_message_id", ErrInvalid)
	}
	if _, err := uuid.Parse(req.SourceMessageId); err != nil {
		return nil, false, fmt.Errorf("%w: malformed source_message_id", ErrInvalid)
	}
	// The forwarder must be able to read the source (source-chat membership)
	// and place the copy (target-chat membership).

	ok, err := s.db.IsMember(ctx, senderID, req.SourceConversationId)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, ErrNotFound
	}
	ok, err = s.db.IsMember(ctx, senderID, req.ConversationId)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return nil, false, ErrNotFound
	}
	src, err := s.db.MessageByID(ctx, req.SourceConversationId, req.SourceMessageId)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	if src.DeletedAt != nil {
		return nil, false, ErrNotFound
	}
	ref, err := protojson.Marshal(&rpc.ForwardRef{
		ConversationId: src.ConversationID,
		MessageId:      src.ID,
		Seq:            uint64(src.Seq),
		SenderId:       src.SenderID,
	})
	if err != nil {
		return nil, false, err
	}
	var replyPtr *int64
	if req.ReplyToSeq != nil {
		v := int64(*req.ReplyToSeq)
		replyPtr = &v
	}
	var created bool
	var row *store.MessageRow
	err = s.db.WithTx(ctx, func(tx pgx.Tx) error {
		c, r, err := s.db.InsertMessageTx(ctx, tx,
			req.ConversationId, senderID, req.ClientMessageId, src.Kind, src.Content, replyPtr, ref)
		created, row = c, r
		return err
	})
	if err != nil {
		return nil, false, err
	}
	if created {
		s.metrics.MessagesSent.Inc()
	}
	return Proto(row), created, nil
}

// Edit updates an owned message's content. Text messages stay text; media
// messages may only change the caption (the file reference is immutable).
func (s *Service) Edit(ctx context.Context, senderID, chatID, msgID string, newContent *rpc.MessageContent) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	row, err := s.owned(ctx, chatID, msgID, senderID)
	if err != nil {
		return nil, err
	}
	contentBytes, err := s.resolveContentForRow(ctx, senderID, row, newContent)
	if err != nil {
		return nil, err
	}
	updated, err := s.db.EditMessage(ctx, chatID, msgID, contentBytes)
	if err != nil {
		return nil, err
	}
	out := Proto(updated)
	if err := s.stampIfPinned(ctx, chatID, out); err != nil {
		return nil, err
	}
	if err := s.attachReactions(ctx, chatID, out, senderID); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteForEveryone tombstones a message owned by the caller.
func (s *Service) DeleteForEveryone(ctx context.Context, senderID, chatID, msgID string) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	if _, err := s.owned(ctx, chatID, msgID, senderID); err != nil {
		return nil, err
	}
	row, err := s.db.SoftDeleteMessage(ctx, chatID, msgID)
	if err != nil {
		return nil, err
	}
	// Deleting the pinned message clears the conversation pin (single-pin
	// policy). The caller broadcasts the unpin via the MessagePinned event.
	if _, err := s.db.ClearPinIfMessage(ctx, chatID, msgID); err != nil {
		return nil, err
	}
	return Proto(row), nil
}

// owned loads a message and asserts the caller is its sender.
func (s *Service) owned(ctx context.Context, chatID, msgID, senderID string) (*store.MessageRow, error) {
	row, err := s.db.MessageByID(ctx, chatID, msgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.SenderID != senderID {
		return nil, ErrNotOwned
	}
	return row, nil
}

// MarkRead raises the caller's read watermark, returning the effective seq.
func (s *Service) MarkRead(ctx context.Context, userID, chatID string, seq int64) (int64, error) {
	return s.db.MarkRead(ctx, chatID, userID, seq)
}

// MarkDelivered raises the caller's delivery watermark.
func (s *Service) MarkDelivered(ctx context.Context, userID, chatID string, seq int64) (int64, error) {
	return s.db.MarkDelivered(ctx, chatID, userID, seq)
}

const maxEmojiLen = 16

// React sets (replace) or removes the caller's reaction on a message. With
// remove=false, emoji must be non-empty and replaces any prior reaction of
// the caller; with remove=true the caller's reaction is cleared regardless of
// emoji. The returned message carries the updated per-observer summary.
func (s *Service) React(ctx context.Context, userID, chatID, msgID, emoji string, remove bool) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	if len([]rune(emoji)) > maxEmojiLen {
		return nil, fmt.Errorf("%w: emoji too long", ErrInvalid)
	}
	row, err := s.db.MessageByID(ctx, chatID, msgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if !remove {
		if emoji == "" {
			return nil, fmt.Errorf("%w: emoji required", ErrInvalid)
		}
		if err := s.db.SetReaction(ctx, chatID, msgID, userID, emoji); err != nil {
			return nil, err
		}
	} else if err := s.db.ClearReaction(ctx, chatID, msgID, userID); err != nil {
		return nil, err
	}
	out := Proto(row)
	if err := s.stampIfPinned(ctx, chatID, out); err != nil {
		return nil, err
	}
	if err := s.attachReactions(ctx, chatID, out, userID); err != nil {
		return nil, err
	}
	return out, nil
}

// List paginates backwards (newest first) from beforeSeq, hydrating reactions
// for the observer.
func (s *Service) List(ctx context.Context, chatID string, beforeSeq int64, limit int, observer string) ([]*rpc.Message, uint64, error) {
	watermark, err := s.db.ConversationLastSeq(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.ListMessagesBefore(ctx, chatID, beforeSeq, limit)
	if err != nil {
		return nil, 0, err
	}
	out, err := s.toProtoList(ctx, chatID, rows, observer)
	if err != nil {
		return nil, 0, err
	}
	return out, uint64(watermark), nil
}

// Difference returns every message strictly after afterSeq, ascending, with
// reactions hydrated for the observer.
func (s *Service) Difference(ctx context.Context, chatID string, afterSeq int64, limit int, observer string) ([]*rpc.Message, uint64, error) {
	watermark, err := s.db.ConversationLastSeq(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.ListMessagesAfter(ctx, chatID, afterSeq, limit)
	if err != nil {
		return nil, 0, err
	}
	out, err := s.toProtoList(ctx, chatID, rows, observer)
	if err != nil {
		return nil, 0, err
	}
	return out, uint64(watermark), nil
}

// Search runs a per-chat full-text query over message bodies and captions,
// newest first, paginated backwards via beforeSeq. The observer param
// hydrates per-observer data (own reactions). It is the same contract as
// List, so the client wires search results through the identical hydration
// path that difference-sync already uses.
func (s *Service) Search(ctx context.Context, chatID, query string, beforeSeq int64, limit int, observer string) ([]*rpc.Message, uint64, error) {
	if strings.TrimSpace(query) == "" {
		return nil, 0, ErrInvalid
	}
	watermark, err := s.db.ConversationLastSeq(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	ok, err := s.db.IsMember(ctx, observer, chatID)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, ErrNotFound
	}
	rows, err := s.db.SearchMessages(ctx, chatID, query, beforeSeq, limit)
	if err != nil {
		return nil, 0, err
	}
	out, err := s.toProtoList(ctx, chatID, rows, observer)
	if err != nil {
		return nil, 0, err
	}
	return out, uint64(watermark), nil
}

// GlobalSearch runs a cross-chat full-text query for the observer, newest
// first. Membership gating happens inside the store query. kind restricts to
// "text", "media" or "file" rows ("" = any); beforeTS/beforeID paginate
// backwards past the given (created_at, id) cursor. Hits are the same wire
// Messages as List, carrying their own conversation_id so the client can jump.
func (s *Service) GlobalSearch(ctx context.Context, query, kind string, beforeTS int64, beforeID string, limit int, observer string) ([]*rpc.Message, error) {
	if strings.TrimSpace(query) == "" {
		return nil, ErrInvalid
	}
	rows, err := s.db.SearchMessagesGlobal(ctx, observer, query, kind, beforeTS, beforeID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*rpc.Message, 0, len(rows))
	for i := range rows {
		m := Proto(&rows[i])
		m.Reactions = nil
		out = append(out, m)
	}
	return out, nil
}

// the row kind ("text", "media", "file"). Media references are resolved
// through the file resolver so stored metadata is authoritative.
func (s *Service) resolveContent(ctx context.Context, ownerID string, c *rpc.MessageContent) ([]byte, string, error) {
	switch t := c.GetType().(type) {
	case *rpc.MessageContent_Text:
		return marshalContent(c)
	case *rpc.MessageContent_Media:
		fileID, err := mediaFileID(t.Media)
		if err != nil {
			return nil, "", err
		}
		file, err := s.files.Resolve(ctx, ownerID, fileID)
		if err != nil {
			return nil, "", fmt.Errorf("%w: media file unavailable", ErrNotFound)
		}
		return marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Media{
			Media: &rpc.MediaContent{File: file, Caption: t.Media.GetCaption()},
		}})
	default:
		return nil, "", fmt.Errorf("%w: empty content", ErrInvalid)
	}
}

// resolveContentForRow validates an Edit against the stored message: the
// content case must match and media file references cannot change.
func (s *Service) resolveContentForRow(ctx context.Context, ownerID string, row *store.MessageRow, c *rpc.MessageContent) ([]byte, error) {
	switch row.Kind {
	case "text":
		if _, ok := c.GetType().(*rpc.MessageContent_Text); !ok {
			return nil, fmt.Errorf("%w: a text message can only be edited as text", ErrInvalid)
		}
		b, _, err := marshalContent(c)
		return b, err
	case "media", "file":
		t, ok := c.GetType().(*rpc.MessageContent_Media)
		if !ok {
			return nil, fmt.Errorf("%w: a media message can only be edited as media", ErrInvalid)
		}
		fileID, err := mediaFileID(t.Media)
		if err != nil {
			return nil, err
		}
		existing := mediaFromBytes(row.Content)
		if existing == nil || existing.GetFile().GetId() != fileID {
			return nil, fmt.Errorf("%w: media file reference cannot change", ErrInvalid)
		}
		file, err := s.files.Resolve(ctx, ownerID, fileID)
		if err != nil {
			return nil, fmt.Errorf("%w: media file unavailable", ErrNotFound)
		}
		b, _, err := marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Media{
			Media: &rpc.MediaContent{File: file, Caption: t.Media.GetCaption()},
		}})
		return b, err
	default:
		return nil, fmt.Errorf("%w: unsupported stored message kind", ErrInvalid)
	}
}

// mediaFileID extracts and syntactically checks the file id of a media content.
func mediaFileID(media *rpc.MediaContent) (string, error) {
	if media == nil || media.GetFile() == nil || media.GetFile().GetId() == "" {
		return "", fmt.Errorf("%w: media file required", ErrInvalid)
	}
	if _, err := uuid.Parse(media.GetFile().GetId()); err != nil {
		return "", fmt.Errorf("%w: malformed file id", ErrInvalid)
	}
	return media.GetFile().GetId(), nil
}

// mediaFromBytes pulls the media variant out of stored jsonb, if present.
func mediaFromBytes(content []byte) *rpc.MediaContent {
	var parsed rpc.MessageContent
	if err := protojson.Unmarshal(content, &parsed); err != nil {
		return nil
	}
	return parsed.GetMedia()
}

// marshalContent validates a fully-resolved content and returns its jsonb
// payload plus the row kind. It is pure (no DB) so it is unit-testable.
func marshalContent(c *rpc.MessageContent) ([]byte, string, error) {
	if c == nil {
		return nil, "", fmt.Errorf("%w: empty content", ErrInvalid)
	}
	switch t := c.GetType().(type) {
	case *rpc.MessageContent_Text:
		text := t.Text
		if text == nil || text.GetText() == "" {
			return nil, "", fmt.Errorf("%w: text required", ErrInvalid)
		}
		if len(text.GetText()) > maxTextLen {
			return nil, "", fmt.Errorf("%w: text too long", ErrInvalid)
		}
		if err := validateTextEntities(text); err != nil {
			return nil, "", err
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Text{Text: text},
		})
		return b, "text", err
	case *rpc.MessageContent_Media:
		media := t.Media
		if media == nil || media.GetFile() == nil || media.GetFile().GetId() == "" {
			return nil, "", fmt.Errorf("%w: media file required", ErrInvalid)
		}
		if len(media.GetCaption()) > maxCaptionLen {
			return nil, "", fmt.Errorf("%w: caption too long", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Media{Media: media},
		})
		if err != nil {
			return nil, "", err
		}
		kind := "file"
		if media.GetFile().GetKind() == rpc.MediaKind_MEDIA_KIND_PHOTO {
			kind = "media"
		}
		return b, kind, nil
	default:
		return nil, "", fmt.Errorf("%w: unsupported content", ErrInvalid)
	}
}

// validateTextEntities checks that every text-formatting entity lies inside the
// text payload. Offsets and lengths are byte-based (matching the protojson wire
// form and Go's len()), each span must be non-empty, and only known entity
// types are accepted.
func validateTextEntities(text *rpc.TextContent) error {
	entities := text.GetEntities()
	if len(entities) > maxTextEntities {
		return fmt.Errorf("%w: too many entities", ErrInvalid)
	}
	n := len(text.GetText())
	for _, e := range entities {
		if e == nil {
			continue
		}
		switch e.GetType() {
		case rpc.EntityType_ENTITY_TYPE_BOLD, rpc.EntityType_ENTITY_TYPE_ITALIC,
			rpc.EntityType_ENTITY_TYPE_MENTION, rpc.EntityType_ENTITY_TYPE_URL,
			rpc.EntityType_ENTITY_TYPE_PRE:
		default:
			return fmt.Errorf("%w: unknown entity type", ErrInvalid)
		}
		if e.GetLength() == 0 || uint64(e.GetOffset())+uint64(e.GetLength()) > uint64(n) {
			return fmt.Errorf("%w: text entity out of bounds", ErrInvalid)
		}
	}
	return nil
}

// kindFromRow maps the stored messages.kind to the wire MessageKind. Unknown
// rows degrade to TEXT so pre-media data keeps rendering as before.
func kindFromRow(kind string) rpc.MessageKind {
	switch kind {
	case "media":
		return rpc.MessageKind_MESSAGE_KIND_MEDIA
	case "file":
		return rpc.MessageKind_MESSAGE_KIND_FILE
	default:
		return rpc.MessageKind_MESSAGE_KIND_TEXT
	}
}

// attachReactions merges the per-observer reaction summary onto a single
// converted message.
func (s *Service) attachReactions(ctx context.Context, chatID string, m *rpc.Message, observer string) error {
	reacts, err := s.db.ReactionsForMessage(ctx, chatID, m.GetId(), observer)
	if err != nil {
		return err
	}
	m.Reactions = reactionsToProto(reacts)
	return nil
}

// listPin loads the conversation's pin once for a list, tolerating "none".
func listPin(ctx context.Context, db *store.DB, chatID string) (*store.Pin, error) {
	pin, err := db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return pin, err
}

// toProtoList converts rows to wire form, hydrating reactions for the
// observer with a single batched query (no N+1).
func (s *Service) toProtoList(ctx context.Context, chatID string, rows []store.MessageRow, observer string) ([]*rpc.Message, error) {
	ids := make([]string, 0, len(rows))
	for i := range rows {
		ids = append(ids, rows[i].ID)
	}
	reacts, err := s.db.ReactionsForMessages(ctx, chatID, ids, observer)
	if err != nil {
		return nil, err
	}
	pin, err := listPin(ctx, s.db, chatID)
	if err != nil {
		return nil, err
	}
	out := make([]*rpc.Message, 0, len(rows))
	for i := range rows {
		m := Proto(&rows[i])
		m.Reactions = reactionsToProto(reacts[rows[i].ID])
		if pin != nil && pin.MessageID == rows[i].ID {
			stampPinned(m, pin)
		}
		out = append(out, m)
	}
	return out, nil
}

// stampPinned sets the wire pinned_at/pinned_by fields from a pin row.
func stampPinned(m *rpc.Message, pin *store.Pin) {
	at := uint64(pin.CreatedAt.UnixMilli())
	m.PinnedAt = &at
	by := pin.PinnedBy
	m.PinnedBy = &by
}

func reactionsToProto(in []store.Reaction) []*rpc.Reaction {
	if len(in) == 0 {
		return nil
	}
	out := make([]*rpc.Reaction, 0, len(in))
	for _, r := range in {
		out = append(out, &rpc.Reaction{Emoji: r.Emoji, Count: uint32(r.Count), Mine: r.Mine})
	}
	return out
}

// Proto converts a stored row to its wire form, preserving content jsonb.
func Proto(row *store.MessageRow) *rpc.Message {
	m := &rpc.Message{
		Id:              row.ID,
		ConversationId:  row.ConversationID,
		Seq:             uint64(row.Seq),
		SenderId:        row.SenderID,
		ClientMessageId: row.ClientMessageID,
		Kind:            kindFromRow(row.Kind),
		CreatedAt:       uint64(row.CreatedAt.UnixMilli()),
	}
	if row.ReplyToSeq != nil {
		v := uint64(*row.ReplyToSeq)
		m.ReplyToSeq = &v
	}
	if row.EditedAt != nil {
		v := uint64(row.EditedAt.UnixMilli())
		m.EditedAt = &v
	}
	if row.DeletedAt != nil {
		v := uint64(row.DeletedAt.UnixMilli())
		m.DeletedAt = &v
	}
	if len(row.Content) > 0 {
		var content rpc.MessageContent
		if err := protojson.Unmarshal(row.Content, &content); err == nil {
			m.Content = &content
		}
	}
	if len(row.ForwardedFrom) > 0 {
		var ref rpc.ForwardRef
		if err := protojson.Unmarshal(row.ForwardedFrom, &ref); err == nil {
			m.ForwardedFrom = &ref
		}
	}
	return m
}

// Pin sets the conversation's pinned message. Any member may pin; pinning a
// new message replaces the previous pin (single-pin policy). The returned
// message carries the pinned_at/pinned_by stamp.
func (s *Service) Pin(ctx context.Context, userID, chatID, msgID string) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	row, err := s.db.MessageByID(ctx, chatID, msgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.DeletedAt != nil {
		return nil, ErrNotFound
	}
	pin, err := s.db.SetPin(ctx, chatID, msgID, userID)
	if err != nil {
		return nil, err
	}
	out := Proto(row)
	stampPinned(out, pin)
	return out, nil
}

// Unpin clears the conversation's pinned message.
func (s *Service) Unpin(ctx context.Context, chatID string) error {
	return s.db.ClearPin(ctx, chatID)
}

// IsPinned reports whether msgID is the conversation's current pin. Used by
// "delete for everyone" to decide whether to broadcast an unpin.
func (s *Service) IsPinned(ctx context.Context, chatID, msgID string) (bool, error) {
	pin, err := s.db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return pin.MessageID == msgID, nil
}

// Pinned returns the conversation's pinned message plus its stamp, or
// (nil, false, nil) when nothing is pinned. The observer hydrates per-observer
// reaction data on the returned message.
func (s *Service) Pinned(ctx context.Context, observer, chatID string) (*rpc.Message, bool, error) {
	pin, err := s.db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	row, err := s.db.MessageByID(ctx, chatID, pin.MessageID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	out := Proto(row)
	stampPinned(out, pin)
	if err := s.attachReactions(ctx, chatID, out, observer); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// stampIfPinned stamps a single message when it is the chat's current pin.
func (s *Service) stampIfPinned(ctx context.Context, chatID string, m *rpc.Message) error {
	if m.GetId() == "" {
		return nil
	}
	pin, err := s.db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if pin.MessageID == m.GetId() {
		stampPinned(m, pin)
	}
	return nil
}
