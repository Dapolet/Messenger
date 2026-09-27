package wsgateway

import (
	"context"
	"encoding/json"
	"math/rand"
	"time"

	"github.com/coder/websocket"

	"bloom/server/internal/rpc"
)

// membershipReaperInterval bounds how long a client's view of its conversation
// membership may lag the database.
//
// The realtime fan-out routes every message through Client.chatIDs, read under
// the gateway lock on the hot path — a database query per target per message
// is not affordable. The snapshot is therefore allowed to be briefly stale,
// but never indefinitely: without this bound, a user removed from a
// conversation would keep receiving its live messages until they reconnected.
const membershipReaperInterval = 30 * time.Second

// ChatIDsRevoked is the websocket close code sent when the server revokes a
// socket's conversation membership. It is distinct from a routine closure so
// the client can tell "the server dropped me" apart from a network drop and
// refetch its chat list instead of resuming against stale membership.
const ChatIDsRevoked = websocket.StatusCode(4003)

// hasChat reports whether the client is entitled to conversation traffic.
// Caller must hold g.mu for reading or writing.
func (c *Client) hasChat(chatID string) bool {
	_, ok := c.chatIDs[chatID]
	return ok
}

// setChatIDs reconciles the snapshot in place rather than replacing the map,
// so pointers held by concurrent readers stay valid. Caller must hold g.mu for
// writing. It returns the number of conversations gained and lost.
func (c *Client) setChatIDs(next map[string]struct{}) (gained, lost int) {
	for id := range c.chatIDs {
		if _, ok := next[id]; !ok {
			delete(c.chatIDs, id)
			lost++
		}
	}
	for id := range next {
		if _, ok := c.chatIDs[id]; !ok {
			c.chatIDs[id] = struct{}{}
			gained++
		}
	}
	return gained, lost
}

// requireMember is a live authorization check for handlers that cannot rely on
// the membership snapshot: those whose backing service has no database access
// of its own (typing), and any request arriving on a socket that may predate a
// membership change.
func (g *Gateway) requireMember(ctx context.Context, userID, chatID string) bool {
	ok, err := g.db.IsMember(ctx, userID, chatID)
	if err != nil {
		g.logger.Warn("ws: membership check failed", "err", err, "user", userID, "chat", chatID)
		// Fail closed: a database error must never become an authorization.
		return false
	}
	return ok
}

// startMembershipReaper keeps every live socket's entitlement in step with the
// database. It returns immediately; the sweep runs until ctx is done.
func (g *Gateway) startMembershipReaper(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(jitter(membershipReaperInterval))
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				g.sweepMembership(ctx)
			}
		}
	}()
}

// jitter spreads the sweep across the window [d/2, d) so that gateway nodes
// booted at the same time do not query the membership table in lockstep. The
// result never reaches d, which is what keeps membershipReaperInterval an
// honest upper bound on how long a revoked member can still receive traffic.
func jitter(d time.Duration) time.Duration {
	half := int64(d / 2)
	if half < 1 {
		half = 1
	}
	return d/2 + time.Duration(rand.Int63n(half))
}

// sweepMembership reconciles every local socket against the current membership
// rows.
//
// Losing a conversation is a revocation and closes the socket, so a removed
// member cannot carry on receiving traffic. Gaining one is not: with groups and
// channels a single approved join request would otherwise close the socket of
// every member the reaper happens to observe, and on a 200k-member chat that is
// a reconnect storm. Instead the snapshot is updated in place — the socket is
// entitled from the next message onward — and the user is told to refetch its
// chat list via ChatsUpdated, the same contract Saved Messages already uses.
//
// Granting ahead of the client is safe in both directions: a client that sees
// traffic for a chat it has not listed yet matches on known chat ids and drops
// the chat-list row, then picks the chat up on the ChatsUpdated refetch.
func (g *Gateway) sweepMembership(ctx context.Context) {
	g.mu.Lock()
	// One query per user rather than per socket: a user with several devices
	// connected to this node shares a single membership lookup.
	byUser := make(map[string][]*Client)
	for c := range g.clients {
		byUser[c.userID] = append(byUser[c.userID], c)
	}
	g.mu.Unlock()

	for userID, clients := range byUser {
		next, err := g.db.ChatIDsForUser(ctx, userID)
		if err != nil {
			// Leave the snapshots untouched and retry next sweep: an
			// unavailable database must not evict healthy sockets.
			g.logger.Warn("ws: membership refresh failed", "err", err, "user", userID)
			continue
		}
		for _, c := range clients {
			if c.ctx.Err() != nil {
				continue
			}
			g.mu.Lock()
			if _, ok := g.clients[c]; !ok {
				g.mu.Unlock()
				continue // disconnected mid-sweep
			}
			gained, lost := c.setChatIDs(next)
			g.mu.Unlock()

			switch {
			case lost > 0:
				g.logger.Info("ws: membership revoked, closing socket",
					"user", userID, "session", c.sessionID, "gained", gained, "lost", lost)
				c.closeWith(ChatIDsRevoked, "membership changed")
			case gained > 0:
				g.logger.Info("ws: membership granted", "user", userID,
					"session", c.sessionID, "gained", gained)
				g.notifyChatsChanged(userID)
			}
		}
	}
}

// notifyChatsChanged tells every device of a user that its chat list is stale.
// Devices not currently connected are not tracked here; they pick the change up
// from GET /v1/chats on their next sync.
func (g *Gateway) notifyChatsChanged(userID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := g.PublishUser(ctx, userID, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_ChatsUpdated{ChatsUpdated: &rpc.ChatsUpdated{}},
	}); err != nil {
		g.logger.Warn("ws: chats-updated publish failed", "user", userID, "error", err)
	}
}

// EvictChat revokes a conversation from every local socket belonging to userID.
// A blank userID revokes it from all of them, which is what a delete-for-everyone
// needs.
//
// Entitlement is dropped synchronously and the sockets are closed afterwards, so
// the caller -- a moderation request, typically -- returns as soon as the
// in-memory snapshot no longer names the chat, and nothing further can be
// delivered to it even if the close handshake is still in flight.
func (g *Gateway) EvictChat(userID, chatID string) {
	rev := revocation{ChatID: chatID, UserID: userID}
	g.revokeLocally(rev)
	go g.publishRevocation(rev)
}

// publishRevocation tells the other nodes to invalidate their own snapshots.
//
// Without this a removed member keeps reading the conversation from any node
// that did not process the removal, until that node's reaper runs -- the chatIDs
// snapshot is the only thing route consults when authorising a delivery.
func (g *Gateway) publishRevocation(rev revocation) {
	payload, err := json.Marshal(rev)
	if err != nil {
		g.logger.Warn("ws: revocation encode failed", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := g.rdb.Publish(ctx, controlChannel, payload).Err(); err != nil {
		g.logger.Warn("ws: revocation publish failed", "chat", rev.ChatID, "error", err)
	}
}

// handleRevocation applies a control message to this node's sockets. It runs on
// the pub/sub loop, so the work must stay bounded by the local client set.
func (g *Gateway) handleRevocation(payload []byte) {
	var rev revocation
	if err := json.Unmarshal(payload, &rev); err != nil {
		g.logger.Warn("ws: revocation decode failed", "error", err)
		return
	}
	if rev.ChatID == "" {
		g.logger.Warn("ws: revocation with no chat id")
		return
	}
	g.revokeLocally(rev)
}

// revokeLocally drops the revoked chat from the matching local sockets'
// entitlement and then closes them.
//
// The snapshot edit happens under the gateway lock and is what stops the leak;
// the closes happen off the lock and off the caller's goroutine, because a
// close handshake waits on the peer and must not hold up a moderation request or
// the pub/sub loop.
func (g *Gateway) revokeLocally(rev revocation) {
	g.mu.Lock()
	type victim struct {
		client *Client
		chatID string
	}
	var victims []victim
	for c := range g.clients {
		if rev.UserID != "" && c.userID != rev.UserID {
			continue
		}
		if !c.hasChat(rev.ChatID) {
			continue
		}
		delete(c.chatIDs, rev.ChatID)
		victims = append(victims, victim{c, rev.ChatID})
	}
	g.mu.Unlock()

	for _, v := range victims {
		g.logger.Info("ws: evicting chat from socket",
			"user", v.client.userID, "chat", v.chatID, "session", v.client.sessionID)
		v := v
		go v.client.closeWith(ChatIDsRevoked, "membership changed")
	}
}

// closeWith closes the socket with a specific close code so a membership
// revocation is distinguishable from a routine disconnect by the client.
//
// The websocket is closed *before* the context is cancelled, and the order is
// load-bearing. Cancelling c.ctx first unblocks readLoop's in-flight
// conn.Read, whose deferred c.close() tears the connection down, so a
// conn.Close(code, reason) that follows has nothing left to write a close frame
// to and the client sees an abnormal closure (-1) instead of ChatIDsRevoked.
// Closing first performs the close handshake, sending the code and reason while
// the connection is still alive; cancelling afterwards is what releases the
// read loop.
func (c *Client) closeWith(code websocket.StatusCode, reason string) {
	c.closed.Store(true)
	c.once.Do(func() {
		// Close performs the handshake: it sends the code and reason and waits
		// briefly for the peer to echo, so the revocation is the last frame the
		// client sees.
		if err := c.conn.Close(code, reason); err != nil {
			// A peer that has already gone away is normal here; the close code
			// simply has nobody left to receive it.
			c.gw.logger.Debug("ws: close handshake failed", "code", code, "error", err)
		}
		// Only now release the read loop, which the close above has left blocked.
		c.cancel()
		c.gw.unregister(c)
	})
}
