// Package messages implements the realtime message pipeline: validated sends
// through the transactional per-chat sequence allocator, edits, soft deletes,
// read/delivered receipts, pagination and difference sync. Wire (proto) types
// are converted here so callers never touch the DB row shape.
package messages

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"

	"morse/server/internal/observability"
	"morse/server/internal/rpc"
	"morse/server/internal/store"
)

const maxTextLen = 4096

var (
	ErrInvalid   = errors.New("messages: invalid input")
	ErrNotFound  = errors.New("messages: not found")
	ErrNotOwned  = errors.New("messages: can only edit/delete own messages")
)

type Service struct {
	db      *store.DB
	metrics *observability.Metrics
}

func New(db *store.DB, metrics *observability.Metrics) *Service {
	return &Service{db: db, metrics: metrics}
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
	contentBytes, err := marshalTextContent(req.GetContent())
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
			req.ConversationId, senderID, req.ClientMessageId, "text", contentBytes, replyPtr)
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

// Edit updates an owned message's content.
func (s *Service) Edit(ctx context.Context, senderID, chatID, msgID string, newContent *rpc.MessageContent) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	contentBytes, err := marshalTextContent(newContent)
	if err != nil {
		return nil, err
	}
	if _, err := s.owned(ctx, chatID, msgID, senderID); err != nil {
		return nil, err
	}
	updated, err := s.db.EditMessage(ctx, chatID, msgID, contentBytes)
	if err != nil {
		return nil, err
	}
	return Proto(updated), nil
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

// List paginates backwards (newest first) from beforeSeq.
func (s *Service) List(ctx context.Context, chatID string, beforeSeq int64, limit int) ([]*rpc.Message, uint64, error) {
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
	return toProtoList(rows), uint64(watermark), nil
}

// Difference returns every message strictly after afterSeq, ascending.
func (s *Service) Difference(ctx context.Context, chatID string, afterSeq int64, limit int) ([]*rpc.Message, uint64, error) {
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
	return toProtoList(rows), uint64(watermark), nil
}

// marshalTextContent validates a text message and returns its jsonb payload.
func marshalTextContent(c *rpc.MessageContent) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("%w: empty content", ErrInvalid)
	}
	text := c.GetText()
	if text == nil || text.GetText() == "" {
		return nil, fmt.Errorf("%w: text required", ErrInvalid)
	}
	if len(text.GetText()) > maxTextLen {
		return nil, fmt.Errorf("%w: text too long", ErrInvalid)
	}
	return protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
		Type: &rpc.MessageContent_Text{Text: text},
	})
}

func toProtoList(rows []store.MessageRow) []*rpc.Message {
	out := make([]*rpc.Message, 0, len(rows))
	for i := range rows {
		out = append(out, Proto(&rows[i]))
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
		Kind:            rpc.MessageKind_MESSAGE_KIND_TEXT,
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
	return m
}