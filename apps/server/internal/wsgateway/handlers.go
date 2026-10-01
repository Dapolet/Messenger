package wsgateway

import (
	"context"
	"errors"
	"fmt"
	"time"

	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
)

// dispatch routes one inbound envelope. Handlers run synchronously in the
// connection's read loop, preserving per-connection message ordering.
func (g *Gateway) dispatch(c *Client, env *rpc.ClientEnvelope) {
	reqID := env.RequestId
	switch m := env.Msg.(type) {
	case *rpc.ClientEnvelope_Heartbeat:
		_ = g.presence.Touch(c.ctx, c.userID)
		c.pong(reqID)
	case *rpc.ClientEnvelope_SyncQuery:
		g.handleSyncQuery(c, reqID, m.SyncQuery)
	case *rpc.ClientEnvelope_SendMessage:
		g.handleSend(c, reqID, m.SendMessage)
	case *rpc.ClientEnvelope_EditMessage:
		g.handleEdit(c, reqID, m.EditMessage)
	case *rpc.ClientEnvelope_DeleteMessage:
		g.handleDelete(c, reqID, m.DeleteMessage)
	case *rpc.ClientEnvelope_ForwardMessage:
		g.handleForward(c, reqID, m.ForwardMessage)
	case *rpc.ClientEnvelope_ReactMessage:
		g.handleReact(c, reqID, m.ReactMessage)
	case *rpc.ClientEnvelope_VoteMessage:
		g.handleVote(c, reqID, m.VoteMessage)
	case *rpc.ClientEnvelope_ClosePoll:
		g.handleClosePoll(c, reqID, m.ClosePoll)
	case *rpc.ClientEnvelope_ReadUpTo:
		g.handleRead(c, m.ReadUpTo)
	case *rpc.ClientEnvelope_DeliveredUpTo:
		g.handleDelivered(c, m.DeliveredUpTo)
	case *rpc.ClientEnvelope_Typing:
		g.handleTyping(c, m.Typing)
	case *rpc.ClientEnvelope_PresenceSubscribe:
		g.handlePresenceSubscribe(c, reqID, m.PresenceSubscribe)
	case *rpc.ClientEnvelope_PresenceGet:
		g.handlePresenceGet(c, reqID, m.PresenceGet)
	default:
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unsupported message")
	}
}

func (g *Gateway) handleSyncQuery(c *Client, reqID string, q *rpc.SyncQuery) {
	if q == nil {
		return
	}
	cursors := make(map[string]uint64)
	for k, v := range q.GetLastSeqs() {
		cursors[k] = v
	}
	// Live membership, not the snapshot: Gaps intersects the entitlement set
	// with the client's cursors, and a snapshot that still listed a
	// conversation the user has left would disclose that thread's watermark.
	membership, err := g.db.ChatIDsForUser(c.ctx, c.userID)
	if err != nil {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_INTERNAL, "sync unavailable")
		return
	}
	gaps, err := g.sync.Gaps(c.ctx, membership, cursors)
	if err != nil {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_INTERNAL, "sync unavailable")
		return
	}
	for _, gap := range gaps {
		c.sendEnvelope(&rpc.ServerEnvelope{Msg: &rpc.ServerEnvelope_SyncGap{SyncGap: gap}})
	}
}

func (g *Gateway) handleSend(c *Client, reqID string, req *rpc.SendMessage) {
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not a member")
		return
	}
	msg, created, err := g.messages.Send(c.ctx, c.userID, req)
	if err != nil {
		g.sendMessageError(c, reqID, err)
		return
	}
	c.sendEnvelope(&rpc.ServerEnvelope{
		RequestId: reqID,
		Msg: &rpc.ServerEnvelope_Ack{Ack: &rpc.Ack{
			ClientMessageId: req.ClientMessageId,
			MessageId:       msg.Id,
			ConversationId:  msg.ConversationId,
			Seq:             msg.Seq,
		}},
	})
	if created {
		// Fan out to every member's node; the sender dedupes its own echo.
		_ = g.PublishChat(c.ctx, msg.ConversationId, &rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_NewMessages{NewMessages: &rpc.NewMessages{
				Messages: []*rpc.Message{msg},
			}},
		})
		g.notifyPush(msg.ConversationId, c.userID, msg)
	}
}

func (g *Gateway) handleForward(c *Client, reqID string, req *rpc.ForwardMessage) {
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not a member")
		return
	}
	msg, created, err := g.messages.Forward(c.ctx, c.userID, req)
	if err != nil {
		g.sendMessageError(c, reqID, err)
		return
	}
	c.sendEnvelope(&rpc.ServerEnvelope{
		RequestId: reqID,
		Msg: &rpc.ServerEnvelope_Ack{Ack: &rpc.Ack{
			ClientMessageId: req.ClientMessageId,
			MessageId:       msg.Id,
			ConversationId:  msg.ConversationId,
			Seq:             msg.Seq,
		}},
	})
	if created {
		_ = g.PublishChat(c.ctx, msg.ConversationId, &rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_NewMessages{NewMessages: &rpc.NewMessages{
				Messages: []*rpc.Message{msg},
			}},
		})
	}
}

func (g *Gateway) handleEdit(c *Client, reqID string, req *rpc.EditMessage) {
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not a member")
		return
	}
	msg, err := g.messages.Edit(c.ctx, c.userID, req.ConversationId, req.MessageId, req.Content)
	if err != nil {
		g.sendMessageError(c, reqID, err)
		return
	}
	_ = g.PublishChat(c.ctx, msg.ConversationId, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_MessageUpdated{MessageUpdated: &rpc.MessageUpdated{Message: msg}},
	})
}

func (g *Gateway) handleDelete(c *Client, reqID string, req *rpc.DeleteMessage) {
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not a member")
		return
	}
	deleted := &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_MessageDeleted{MessageDeleted: &rpc.MessageDeleted{
			ConversationId: req.ConversationId,
			MessageId:      req.MessageId,
			ForEveryone:    req.ForEveryone,
		}},
	}
	if req.ForEveryone {
		// Deleting the pinned message clears the conversation pin, so the
		// members must see a MessagePinned (empty) alongside the tombstone.
		wasPinned, err := g.messages.IsPinned(c.ctx, req.ConversationId, req.MessageId)
		if err != nil {
			g.sendMessageError(c, reqID, err)
			return
		}
		if _, err := g.messages.DeleteForEveryone(c.ctx, c.userID, req.ConversationId, req.MessageId); err != nil {
			g.sendMessageError(c, reqID, err)
			return
		}
		if wasPinned {
			_ = g.PublishChat(c.ctx, req.ConversationId, &rpc.ServerEnvelope{
				Msg: &rpc.ServerEnvelope_MessagePinned{MessagePinned: &rpc.MessagePinned{
					ConversationId: req.ConversationId,
				}},
			})
		}
		_ = g.PublishChat(c.ctx, req.ConversationId, deleted)
	} else {
		// "delete for me": remove locally on this device and tell the user's
		// other devices via their user channel; the server keeps the message.
		c.sendEnvelope(deleted)
		_ = g.PublishUser(c.ctx, c.userID, deleted)
	}
	c.sendEnvelope(&rpc.ServerEnvelope{
		RequestId: reqID,
		Msg:       &rpc.ServerEnvelope_Pong{Pong: &rpc.Pong{ServerTime: uint64(time.Now().UnixMilli())}},
	})
}

func (g *Gateway) handleReact(c *Client, reqID string, req *rpc.ReactMessage) {
	if req == nil {
		return
	}
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not a member")
		return
	}
	msg, err := g.messages.React(c.ctx, c.userID, req.ConversationId, req.MessageId, req.Emoji, req.Remove)
	if err != nil {
		g.sendMessageError(c, reqID, err)
		return
	}
	// Broadcasts carry counts only; each client knows which reactions are its
	// own (mine is recomputed per-observer on page fetch).
	_ = g.PublishChat(c.ctx, msg.ConversationId, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_MessageReacted{MessageReacted: &rpc.MessageReacted{
			ConversationId: msg.ConversationId,
			MessageId:      msg.Id,
			Reactions:      summariesWithoutMine(msg.Reactions),
		}},
	})
}

func summariesWithoutMine(in []*rpc.Reaction) []*rpc.Reaction {
	out := make([]*rpc.Reaction, 0, len(in))
	for _, r := range in {
		out = append(out, &rpc.Reaction{Emoji: r.Emoji, Count: r.Count})
	}
	return out
}

// handleVote casts, moves, or withdraws a poll vote. Membership is checked
// against the socket's loaded chats; the poll itself must exist, not be
// deleted and not be closed (all asserted in the messages service). The
// resulting totals are broadcast as PollUpdated with mine cleared.
func (g *Gateway) handleVote(c *Client, reqID string, req *rpc.VoteMessage) {
	if req == nil {
		return
	}
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not a member")
		return
	}
	poll, err := g.messages.Vote(c.ctx, c.userID, req.ConversationId, req.MessageId, req.OptionId, req.Remove)
	if err != nil {
		g.sendMessageError(c, reqID, err)
		return
	}
	_ = g.PublishChat(c.ctx, req.ConversationId, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_PollUpdated{PollUpdated: &rpc.PollUpdated{
			ConversationId: req.ConversationId,
			MessageId:      req.MessageId,
			Poll:           pollWithoutMine(poll),
		}},
	})
}

// handleClosePoll freezes a poll. Only the poll creator may close it
// (asserted in the messages service with ErrNotOwned).
func (g *Gateway) handleClosePoll(c *Client, reqID string, req *rpc.ClosePoll) {
	if req == nil {
		return
	}
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not a member")
		return
	}
	poll, err := g.messages.ClosePollMessage(c.ctx, c.userID, req.ConversationId, req.MessageId)
	if err != nil {
		g.sendMessageError(c, reqID, err)
		return
	}
	_ = g.PublishChat(c.ctx, req.ConversationId, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_PollUpdated{PollUpdated: &rpc.PollUpdated{
			ConversationId: req.ConversationId,
			MessageId:      req.MessageId,
			Poll:           pollWithoutMine(poll),
		}},
	})
}

// pollWithoutMine rebuilds a poll snapshot for broadcasts: counts + pct are
// kept, but the per-observer mine flag is cleared (each client knows its own
// vote; page fetches recompute mine per-observer).
func pollWithoutMine(p *rpc.Poll) *rpc.Poll {
	out := &rpc.Poll{
		Question:   p.GetQuestion(),
		Closed:     p.GetClosed(),
		Anonymous:  p.GetAnonymous(),
		TotalVotes: p.GetTotalVotes(),
	}
	for _, o := range p.GetOptions() {
		out.Options = append(out.Options, &rpc.PollOption{
			Text:  o.GetText(),
			Id:    o.GetId(),
			Votes: o.GetVotes(),
			Mine:  false,
			Pct:   o.Pct,
		})
	}
	return out
}

func (g *Gateway) handleRead(c *Client, req *rpc.ReadUpTo) {
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		return
	}
	effective, err := g.messages.MarkRead(c.ctx, c.userID, req.ConversationId, int64(req.Seq))
	if err != nil {
		return
	}
	_ = g.PublishChat(c.ctx, req.ConversationId, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_ReadReceipt{ReadReceipt: &rpc.ReadReceipt{
			ConversationId: req.ConversationId,
			UserId:         c.userID,
			Seq:            uint64(effective),
			ReadAt:         uint64(time.Now().UnixMilli()),
		}},
	})
}

func (g *Gateway) handleDelivered(c *Client, req *rpc.DeliveredUpTo) {
	if _, ok := c.chatIDs[req.GetConversationId()]; !ok {
		return
	}
	effective, err := g.messages.MarkDelivered(c.ctx, c.userID, req.ConversationId, int64(req.Seq))
	if err != nil {
		return
	}
	_ = g.PublishChat(c.ctx, req.ConversationId, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_DeliveredReceipt{DeliveredReceipt: &rpc.DeliveredReceipt{
			ConversationId: req.ConversationId,
			UserId:         c.userID,
			Seq:            uint64(effective),
		}},
	})
}

func (g *Gateway) handleTyping(c *Client, req *rpc.Typing) {
	// Live check: the typing service has no database handle of its own, so the
	// snapshot guard below is the only thing standing between a stale socket
	// and a departed member injecting typing indicators into the thread.
	if !g.requireMember(c.ctx, c.userID, req.GetConversationId()) {
		return
	}
	g.mu.RLock()
	entitled := c.hasChat(req.GetConversationId())
	g.mu.RUnlock()
	if !entitled {
		return
	}
	if req.GetIsTyping() && req.UserId != c.userID {
		return // server-authoritative user id
	}
	if req.GetIsTyping() {
		_ = g.typing.Set(c.ctx, req.ConversationId, c.userID)
	} else {
		_ = g.typing.Clear(c.ctx, req.ConversationId, c.userID)
	}
	_ = g.PublishChat(c.ctx, req.ConversationId, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_Typing{Typing: &rpc.Typing{
			ConversationId: req.ConversationId,
			UserId:         c.userID,
			IsTyping:       req.GetIsTyping(),
		}},
	})
}

func (g *Gateway) handlePresenceSubscribe(c *Client, reqID string, req *rpc.PresenceSubscribe) {
	g.logger.Info("ws: presence subscribe", "user", c.userID, "ids", req.GetUserIds())
	items := make([]*rpc.PresenceChanged, 0, len(req.UserIds))
	for _, uid := range req.UserIds {
		if uid == "" || uid == c.userID {
			continue
		}
		g.mu.Lock()
		c.presenceSubs[uid] = struct{}{}
		g.mu.Unlock()
		// Follow the subject's channel so other nodes' transitions reach us.
		g.ensureSubscribed(c.ctx, userChannel(uid))
		items = append(items, g.snapshot(c.ctx, c.userID, uid))
	}
	if len(items) > 0 {
		c.sendEnvelope(&rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_PresenceSnapshot{PresenceSnapshot: &rpc.PresenceSnapshot{Items: items}},
		})
	}
}

func (g *Gateway) handlePresenceGet(c *Client, reqID string, req *rpc.PresenceGet) {
	items := make([]*rpc.PresenceChanged, 0, len(req.UserIds))
	for _, uid := range req.UserIds {
		if uid == "" {
			continue
		}
		items = append(items, g.snapshot(c.ctx, c.userID, uid))
	}
	if len(items) > 0 {
		c.sendEnvelope(&rpc.ServerEnvelope{
			RequestId: reqID,
			Msg:       &rpc.ServerEnvelope_PresenceSnapshot{PresenceSnapshot: &rpc.PresenceSnapshot{Items: items}},
		})
	}
}

func (g *Gateway) snapshot(ctx context.Context, observerID, uid string) *rpc.PresenceChanged {
	st, err := g.presence.Get(ctx, uid)
	if err != nil {
		return &rpc.PresenceChanged{UserId: uid, Presence: &rpc.Presence{}}
	}
	online := st.Online
	lastSeen := st.LastSeenAt
	if !online && !g.lastSeenVisible(ctx, observerID, uid) {
		lastSeen = 0
	}
	return &rpc.PresenceChanged{
		UserId:   uid,
		Presence: &rpc.Presence{Online: online, LastSeenAt: uint64(lastSeen)},
	}
}

func (g *Gateway) sendMessageError(c *Client, reqID string, err error) {
	switch {
	case errors.Is(err, messages.ErrInvalid):
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "invalid message")
	case errors.Is(err, messages.ErrNotFound):
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_NOT_FOUND, "message not found")
	case errors.Is(err, messages.ErrSlowMode):
		// Rate-limited rather than forbidden: the message was well-formed and the
		// sender is allowed to post, just not yet. The remaining wait is in the
		// message so the client can schedule a retry instead of surfacing a
		// generic failure on a bubble the user can see is legitimate.
		var sm *messages.SlowModeError
		retry := 0
		if errors.As(err, &sm) {
			retry = int(sm.RetryAfter.Round(time.Second) / time.Second)
		}
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_RATE_LIMITED,
			fmt.Sprintf("slow mode: retry in %ds", retry))
	case errors.Is(err, messages.ErrSendRateLimited):
		// The same wire shape as slow mode, and deliberately worded differently:
		// this is the server's ceiling rather than a chat setting, so telling the
		// user to look for a slow-mode slider would send them somewhere useless.
		var throttle *messages.ThrottleError
		retry := 0
		if errors.As(err, &throttle) {
			retry = int(throttle.RetryAfter.Round(time.Second) / time.Second)
		}
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_RATE_LIMITED,
			fmt.Sprintf("sending too fast: retry in %ds", retry))
	case errors.Is(err, messages.ErrForbidden):
		// Distinct from not-found: the client is a member and needs to know the
		// difference, so it can disable the composer instead of retrying.
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not permitted in this chat")
	case errors.Is(err, messages.ErrNotOwned):
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_FORBIDDEN, "not your message")
	default:
		c.gw.logger.Warn("ws: message op failed", "error", err)
		c.sendError(reqID, rpc.ErrorCode_ERROR_CODE_INTERNAL, "message operation failed")
	}
}
