package messages

// Channel views and discussion replies.
//
// The split of responsibility here is deliberate. Recording a view is a write
// and belongs to the message service, because the counter it maintains lives on
// the message row. Posting and reading replies is also here, because a reply is
// a message and this service is what writes them.
//
// Neither is reachable from a group, a direct chat, or Saved Messages. A view
// counter on a group message would be a number nobody can act on, and a
// discussion under a group post would let a group reopen a broadcast exchange
// that the broadcast permission model exists to prevent. The kind check is
// therefore part of the operation, not something left to the caller.
//
// A reply is a channel message with thread_root_id set. It is not a conversation
// of its own: replies used to be created in a lazily-spawned group chat per
// post, which cost a conversation row, a membership row and a second chat-list
// entry for every discussion, and put a private conversation inside a broadcast
// channel. Inheriting the channel's stream means a reply is paged, fanned out,
// moderated and deleted by the code that already does all of that.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"bloom/server/internal/audit"
	"bloom/server/internal/perms"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

// RecordView notes that uid has seen a channel post.
//
// It is idempotent per (post, viewer): a repeat call reports counted=false and
// moves nothing. That is what lets a client fire a beacon from every scroll
// settle without a local "did I already send this" cache, which would be wrong
// the moment the user has two devices.
//
// The view row and the denormalized counter are written in one transaction, so
// there is no window in which the total disagrees with the rows behind it.
func (s *Service) RecordView(ctx context.Context, uid, chatID, messageID string) (bool, uint32, error) {
	if _, err := s.authorize(ctx, uid, chatID, ""); err != nil {
		return false, 0, err
	}
	var (
		counted bool
		total   uint32
	)
	err := s.db.WithTx(ctx, func(tx pgx.Tx) error {
		kind, err := s.chatKind(ctx, tx, chatID)
		if err != nil {
			return err
		}
		if kind != "channel" {
			// Reported as invalid rather than not-found: the caller named a
			// resource that exists but does not do this, and hiding that behind
			// 404 would make a client's view-beacon retry loop look like a
			// missing message.
			return fmt.Errorf("%w: views are a channel feature", ErrInvalid)
		}
		// A post that does not exist is ErrNotFound, not a silently counted view.
		var ok bool
		if err := tx.QueryRow(ctx,
			`select true from messages where conversation_id = $1::uuid and id = $2::uuid and deleted_at is null`,
			chatID, messageID).Scan(&ok); err != nil {
			if isNoRows(err) {
				return ErrNotFound
			}
			return err
		}
		counted, err = s.db.RecordViewTx(ctx, tx, chatID, messageID, uid)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx,
			`select view_count from messages where conversation_id = $1::uuid and id = $2::uuid`,
			chatID, messageID).Scan(&total)
	})
	if err != nil {
		return false, 0, err
	}
	return counted, total, nil
}

// Comment posts a reply under a channel post.
//
// The reply is a message in the channel itself, tagged with the post it answers
// via thread_root_id. That is the whole design: a reply is not a second kind of
// message and it does not get its own conversation, so everything the message
// pipeline already does — sequence allocation, keyset paging, realtime fan-out,
// deletion, moderation — applies to it unchanged, and there is no thread row,
// no lazily-created conversation, and no membership bookkeeping to get wrong.
//
// The post is validated to exist in this channel and not be deleted, so a caller
// cannot hang a reply off an arbitrary message id — including one from a private
// chat they can read — by naming a channel they are a member of.
//
// The post is also rejected if it is itself a reply. A discussion is exactly one
// level deep: a reply to a reply is a reply to the post, which keeps the
// expansion a flat list and keeps the root lookup an equality test.
func (s *Service) Comment(ctx context.Context, uid, chatID, postMessageID string, req *rpc.SendMessage) (*rpc.Message, int, bool, error) {
	if req.GetConversationId() != "" && req.GetConversationId() != chatID {
		return nil, 0, false, fmt.Errorf("%w: conversation_id does not match the post's channel", ErrInvalid)
	}
	if req.ClientMessageId == "" {
		return nil, 0, false, fmt.Errorf("%w: client_message_id required", ErrInvalid)
	}
	// Membership and CanComment are checked before content is resolved, so a
	// caller without the permission cannot use this endpoint to probe file
	// metadata by watching how far a request gets before it fails.
	if _, err := s.authorize(ctx, uid, chatID, perms.CanComment); err != nil {
		return nil, 0, false, err
	}
	contentBytes, kind, err := s.resolveContent(ctx, uid, req.GetContent())
	if err != nil {
		return nil, 0, false, err
	}

	var (
		msg        *rpc.Message
		replyCount int
		created    bool
	)
	err = s.db.WithTx(ctx, func(tx pgx.Tx) error {
		chatKind, err := s.chatKind(ctx, tx, chatID)
		if err != nil {
			return err
		}
		if chatKind != "channel" {
			return fmt.Errorf("%w: discussions are a channel feature", ErrInvalid)
		}

		// Re-read the flag inside the transaction rather than trusting whatever the
		// client last saw. An admin switching discussions off and someone hitting
		// send in the same moment must land on one side of the switch, and the
		// database is the only place that ordering is actually decided.
		enabled, err := s.db.DiscussionsEnabled(ctx, tx, chatID)
		if err != nil {
			return err
		}
		if !enabled {
			return ErrDiscussionsDisabled
		}

		// The post must be a live top-level post in this channel. Requiring
		// thread_root_id is null is what makes a discussion one level deep, so
		// this is also the guard that stops nesting.
		if err := tx.QueryRow(ctx, `
			select true from messages
			where conversation_id = $1::uuid
			  and id = $2::uuid
			  and deleted_at is null
			  and thread_root_id is null`,
			chatID, postMessageID).Scan(new(bool)); err != nil {
			if isNoRows(err) {
				return ErrNotFound
			}
			return err
		}

		root := postMessageID
		c, row, err := s.db.InsertMessageTx(ctx, tx,
			chatID, uid, req.ClientMessageId, kind, contentBytes, nil, nil, &root)
		if err != nil {
			return err
		}
		created = c
		if row != nil {
			msg = Proto(row)
		}
		// Read the count back rather than incrementing a value we have not seen.
		// The reply may have raced with another one, and the count this returns is
		// what the client uses to reconcile its own optimistic bump — a number
		// derived from a stale local guess is how two people replying at once end
		// up disagreeing about the total.
		if err := tx.QueryRow(ctx, `
			select count(*) from messages
			where conversation_id = $1::uuid
			  and thread_root_id = $2::uuid
			  and deleted_at is null`, chatID, postMessageID).Scan(&replyCount); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, 0, false, err
	}
	if created {
		s.metrics.MessagesSent.Inc()
	}
	return msg, replyCount, created, nil
}

// ListReplies returns a post's replies, oldest first, for the inline expansion
// under the post.
//
// It requires membership but no particular permission: reading a discussion is
// reading the channel. A channel that has discussions switched off still serves
// its replies here, because switching discussions off is about accepting new
// ones and hiding the affordance, not about making existing history disappear.
func (s *Service) ListReplies(ctx context.Context, uid, chatID, postMessageID string, beforeSeq int64, limit int) ([]*rpc.Message, error) {
	if err := s.requireMember(ctx, uid, chatID); err != nil {
		return nil, err
	}
	// Confirm the post is in this channel before listing anything against it,
	// so a member of some channel cannot enumerate replies by pairing a
	// conversation they can read with a post id from elsewhere.
	if err := s.assertPostInChannel(ctx, chatID, postMessageID); err != nil {
		return nil, err
	}
	rows, err := s.db.ListReplies(ctx, chatID, postMessageID, beforeSeq, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*rpc.Message, 0, len(rows))
	for i := range rows {
		out = append(out, Proto(&rows[i]))
	}
	return out, nil
}

// assertPostInChannel reports ErrNotFound unless messageID is a live message in
// chatID. It is the ownership check every per-post read needs.
func (s *Service) assertPostInChannel(ctx context.Context, chatID, messageID string) error {
	if err := s.db.Pool.QueryRow(ctx, `
		select true from messages
		where conversation_id = $1::uuid and id = $2::uuid and deleted_at is null`,
		chatID, messageID).Scan(new(bool)); err != nil {
		if isNoRows(err) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

// SetDiscussions turns a channel's discussion surface on or off, for an admin.
//
// Switching it off leaves every existing reply in place and readable. The
// alternative — hiding replies from people who already read them, or dropping
// them — would make the toggle destructive in a way no UI affordance suggests.
func (s *Service) SetDiscussions(ctx context.Context, uid, chatID string, enabled bool) error {
	if _, err := s.authorize(ctx, uid, chatID, perms.CanEditChat); err != nil {
		return err
	}
	kind, err := s.chatKind(ctx, s.db.Pool, chatID)
	if err != nil {
		return err
	}
	if kind != "channel" {
		return fmt.Errorf("%w: discussions are a channel feature", ErrInvalid)
	}
	if err := s.db.SetDiscussionsEnabled(ctx, chatID, enabled); err != nil {
		return err
	}
	// Turning discussions off closes the reply surface for every subscriber of
	// the channel at once, which is a moderation act rather than a preference, so
	// it is worth a row of its own even though the write is one boolean.
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      uid,
		Action:     audit.ActionDiscussionsSet,
		TargetKind: audit.TargetChat,
		TargetID:   chatID,
		Detail:     map[string]any{"enabled": enabled},
	})
	return nil
}

// chatKind reads a conversation's kind inside a caller's transaction.
func (s *Service) chatKind(ctx context.Context, q store.Querier, chatID string) (string, error) {
	var kind string
	if err := q.QueryRow(ctx,
		`select kind from conversations where id = $1::uuid`, chatID).Scan(&kind); err != nil {
		if isNoRows(err) {
			return "", ErrNotFound
		}
		return "", err
	}
	return kind, nil
}

// isNoRows reports whether an error is pgx's empty-result sentinel.
func isNoRows(err error) bool {
	return errors.Is(err, pgx.ErrNoRows)
}
