package wsgateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"

	"morse/server/internal/auth"
	"morse/server/internal/chats"
	"morse/server/internal/messages"
	"morse/server/internal/observability"
	"morse/server/internal/presence"
	pushsvc "morse/server/internal/push"
	"morse/server/internal/rpc"
	"morse/server/internal/store"
	internalSync "morse/server/internal/sync"
	"morse/server/internal/typing"
	"morse/server/internal/users"
)

// Gateway is the per-node realtime endpoint. It is stateless: all cross-node
// delivery travels through Redis pub/sub and is fanned out to every local
// socket via classifyChannel.
type Gateway struct {
	logger   *slog.Logger
	rdb      *redis.Client
	db       *store.DB
	metrics  *observability.Metrics
	auth     *auth.AuthService
	chats    *chats.Service
	messages *messages.Service
	presence *presence.Service
	typing   *typing.Service
	sync     *internalSync.Detector
	users    *users.Service
	push     *pushsvc.Service

	mu      sync.RWMutex
	clients map[*Client]struct{}

	psOnce sync.Once
	ps     *redis.PubSub
	subMu  sync.Mutex
	subbed map[string]struct{}

	privMu    sync.Mutex
	privChats map[string]lastSeenEntry
}

// lastSeenEntry caches a privacy decision keyed by subject id (level) or
// observer:subject (direct-chat relationship).
type lastSeenEntry struct {
	value     string
	direct    bool
	fetchedAt time.Time
}

// New wires the gateway with the service composition used by cmd/api.
func New(logger *slog.Logger, rdb *redis.Client, db *store.DB,
	metrics *observability.Metrics, authSvc *auth.AuthService,
	chatsSvc *chats.Service, messagesSvc *messages.Service,
	presenceSvc *presence.Service, typingSvc *typing.Service,
	syncSvc *internalSync.Detector, usersSvc *users.Service,
) *Gateway {

	return &Gateway{
		logger:    logger,
		rdb:       rdb,
		db:        db,
		metrics:   metrics,
		auth:      authSvc,
		chats:     chatsSvc,
		messages:  messagesSvc,
		presence:  presenceSvc,
		typing:    typingSvc,
		sync:      syncSvc,
		users:     usersSvc,
		clients:   make(map[*Client]struct{}),
		subbed:    make(map[string]struct{}),
		privChats: make(map[string]lastSeenEntry),
	}
}

// clientIP best-effort extracts the peer address behind the reverse proxy.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i >= 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return ip
	}
	return r.RemoteAddr
}

// HandleWS upgrades an authenticated request into a Client connection.

// Start eagerly opens the Redis pub/sub connection so the fan-out loop is
// ready before the first socket arrives.
func (g *Gateway) Start() {
	ctx := context.Background()
	g.psOnce.Do(func() {
		g.ps = g.rdb.Subscribe(ctx)
		go g.pubsubLoop()
		g.startMembershipReaper(ctx)
	})
}

// Stop tears down the pub/sub listener and every local socket.
func (g *Gateway) Stop() {
	if g.ps != nil {
		_ = g.ps.Close()
	}
	g.mu.Lock()
	victims := make([]*Client, 0, len(g.clients))
	for c := range g.clients {
		victims = append(victims, c)
	}
	g.mu.Unlock()
	for _, c := range victims {
		c.close()
	}
}

func (g *Gateway) HandleWS(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusUnauthorized)
		return
	}
	claims, err := g.auth.ParseAccessToken(token)
	if err != nil {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	uid := claims.Subject
	sessionID := claims.SessionID
	// The socket must outlive the HTTP request: net/http cancels r.Context()
	// as soon as the handler returns, so derive from Background instead.
	ctx, cancel := context.WithCancel(context.Background())

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// TLS terminates at the reverse proxy in production; Origin is
		// intentionally unchecked for the desktop/dev client.
		InsecureSkipVerify: true,
	})
	if err != nil {
		cancel()
		return
	}
	conn.SetReadLimit(maxPayload)

	chatIDs, err := g.db.ChatIDsForUser(ctx, uid)
	if err != nil {
		conn.Close(websocket.StatusInternalError, "internal error")
		cancel()
		return
	}

	c := &Client{
		gw:           g,
		conn:         conn,
		userID:       uid,
		sessionID:    sessionID,
		ip:           clientIP(r),
		chatIDs:      chatIDs,
		presenceSubs: make(map[string]struct{}),
		out:          make(chan []byte, 64),
		ctx:          ctx,
		cancel:       cancel,
	}

	g.register(c)
	if u, err := g.users.Get(ctx, uid); err == nil {
		c.sendHello(users.ToProto(u, true))
	}
	g.metrics.WSConnections.Inc()
	g.logger.Info("ws connected", "user", uid, "session", sessionID, "ip", clientIP(r))

	go c.writeLoop()
	go c.readLoop()
	// Tear down the request-scoped piece when the socket ends; presence and
	// cleanup run through c.ctx which already outlives the HTTP handler.
	go func() {
		<-c.ctx.Done()
		cancel()
	}()

	offline, err := g.presence.Connect(ctx, uid)
	if err != nil {
		g.logger.Warn("ws: presence connect failed", "error", err)
	}
	g.logger.Info("ws: presence connect", "user", uid, "offline", offline)
	if offline {
		_ = g.PublishUser(ctx, uid, presenceChanged(uid, true, time.Now().UnixMilli()))
	}
}

func (g *Gateway) register(c *Client) {
	g.mu.Lock()
	g.clients[c] = struct{}{}
	g.mu.Unlock()
}

// unregister tears the client out of the local set and mirrors the node-side
// side-effects (typing/presence) of a disconnect. c.ctx is already cancelled
// here, so the side-effects run on a fresh background context.
func (g *Gateway) unregister(c *Client) {
	g.mu.Lock()
	if _, ok := g.clients[c]; !ok {
		g.mu.Unlock()
		return
	}
	delete(g.clients, c)
	g.mu.Unlock()

	g.metrics.WSConnections.Dec()
	c.cancel()
	g.logger.Info("ws disconnected", "user", c.userID, "session", c.sessionID)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for chatID := range c.chatIDs {
		_ = g.typing.ClearAll(ctx, chatID)
	}
	offline, err := g.presence.Disconnect(ctx, c.userID, time.Now().UnixMilli())
	if err != nil {
		g.logger.Warn("ws: presence disconnect failed", "error", err)
	}
	if offline {
		g.logger.Info("ws: presence offline", "user", c.userID)
		if err := g.PublishUser(ctx, c.userID, presenceChanged(c.userID, false, time.Now().UnixMilli())); err != nil {
			g.logger.Warn("ws: presence publish failed", "error", err)
		}
	}
}

// presenceChanged builds a fan-out presence envelope.
func presenceChanged(uid string, online bool, lastSeenMs int64) *rpc.ServerEnvelope {
	return &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_PresenceChanged{PresenceChanged: &rpc.PresenceChanged{
			UserId:   uid,
			Presence: &rpc.Presence{Online: online, LastSeenAt: uint64(lastSeenMs)},
		}},
	}
}

// ---- push ----

func (g *Gateway) SetPush(p *pushsvc.Service) { g.push = p }

func (g *Gateway) notifyPush(chatID, senderID string, msg *rpc.Message) {
	if g.push == nil {
		return
	}
	go g.push.NotifyChatMessage(context.Background(), chatID, senderID, msg)
}

// ---- publishing ----

// PublishChat fans an envelope out to every member of a conversation. Used by
// the WS handlers and the REST surface (e.g. pin events) alike.
func (g *Gateway) PublishChat(ctx context.Context, chatID string, env *rpc.ServerEnvelope) error {
	return g.publish(ctx, chatChannel(chatID), env)
}

// PublishUser fans an envelope out to all of a single user's devices. Used by
// the REST surface (e.g. folder changes) to ping devices to refetch state.
func (g *Gateway) PublishUser(ctx context.Context, userID string, env *rpc.ServerEnvelope) error {
	return g.publish(ctx, userChannel(userID), env)
}

// publish wraps the envelope into byteshol, ensures a Redis subscription exists,
// and publishes for the fan-out loop to deliver to every entitled local socket.
func (g *Gateway) publish(ctx context.Context, channel string, env *rpc.ServerEnvelope) error {
	b, err := proto.Marshal(env)
	if err != nil {
		return err
	}
	g.ensureSubscribed(ctx, channel)
	if err := g.rdb.Publish(ctx, channel, b).Err(); err != nil {
		g.logger.Warn("ws: fanout publish failed", "channel", channel, "error", err)
	}
	g.metrics.RealtimeFanout.Inc()
	return nil
}

func (g *Gateway) ensureSubscribed(ctx context.Context, channel string) {
	g.psOnce.Do(func() {
		g.ps = g.rdb.Subscribe(ctx)
		go g.pubsubLoop()
	})
	g.subMu.Lock()
	if _, ok := g.subbed[channel]; ok {
		g.subMu.Unlock()
		return
	}
	_ = g.ps.Subscribe(ctx, channel)
	g.subbed[channel] = struct{}{}
	g.subMu.Unlock()
}

func (g *Gateway) pubsubLoop() {
	ch := g.ps.Channel()
	for msg := range ch {
		var env rpc.ServerEnvelope
		if err := proto.Unmarshal([]byte(msg.Payload), &env); err != nil {
			g.logger.Warn("ws: fanout unmarshal failed", "error", err)
			continue
		}
		kind, id := classifyChannel(msg.Channel)
		g.route(kind, id, &env)
	}
}

// route delivers a fan-out envelope to every local socket entitled to it.
func (g *Gateway) route(kind ChannelKind, id string, env *rpc.ServerEnvelope) {
	g.mu.RLock()
	var chatTargets, sessionTargets, presenceTargets []*Client
	for c := range g.clients {
		switch kind {
		case ChannelChat:
			if _, ok := c.chatIDs[id]; ok {
				chatTargets = append(chatTargets, c)
			}
		case ChannelUser:
			if _, ok := c.presenceSubs[id]; ok || c.userID == id {
				presenceTargets = append(presenceTargets, c)
			}
		case ChannelSession:
			if c.sessionID == id {
				sessionTargets = append(sessionTargets, c)
			}
		}
	}
	g.mu.RUnlock()

	for _, c := range chatTargets {
		c.sendEnvelope(env)
	}
	for _, c := range sessionTargets {
		c.sendEnvelope(env)
	}
	for _, c := range presenceTargets {
		// Last-seen payloads respect the subject's own privacy tier, applied
		// per observer (the "contacts" tier keys off a shared direct chat).
		c.sendEnvelope(g.maskPresence(c.ctx, c.userID, env))
	}
}

// maskPresence rewrites a PresenceChanged fan-out envelope to drop the
// subject's last-seen timestamp when the observer isn't entitled to it.
// Online state is always visible.
func (g *Gateway) maskPresence(ctx context.Context, observerID string, env *rpc.ServerEnvelope) *rpc.ServerEnvelope {
	pc := env.GetPresenceChanged()
	if pc == nil || pc.GetPresence().GetOnline() {
		return env
	}
	subjectID := pc.GetUserId()
	if observerID == subjectID || observerID == "" || g.lastSeenVisible(ctx, observerID, subjectID) {
		return env
	}
	return &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_PresenceChanged{PresenceChanged: &rpc.PresenceChanged{
			UserId: subjectID,
			Presence: &rpc.Presence{
				Online:     false,
				LastSeenAt: 0,
			},
		}},
	}
}

// lastSeenVisible resolves the subject's stored privacy tier against the
// observer, caching both the tier and the relationship lookup briefly.
func (g *Gateway) lastSeenVisible(ctx context.Context, observerID, subjectID string) bool {
	switch g.lastSeenLevel(ctx, subjectID) {
	case "", "everyone":
		return true
	case "nobody":
		return false
	}
	return g.hasDirectChat(ctx, observerID, subjectID)
}

func (g *Gateway) lastSeenLevel(ctx context.Context, subjectID string) string {
	u, err := g.users.Get(ctx, subjectID)
	if err != nil {
		return "everyone"
	}
	var p struct {
		LastSeen string `json:"last_seen"`
	}
	if len(u.Privacy) > 0 {
		_ = json.Unmarshal(u.Privacy, &p)
	}
	return p.LastSeen
}

func (g *Gateway) hasDirectChat(ctx context.Context, observerID, subjectID string) bool {
	key := observerID + ":" + subjectID
	g.privMu.Lock()
	if e, ok := g.privChats[key]; ok && time.Since(e.fetchedAt) < time.Minute {
		g.privMu.Unlock()
		return e.direct
	}
	g.privMu.Unlock()

	ok, err := g.db.HasDirectChat(ctx, observerID, subjectID)
	if err != nil {
		return true
	}
	g.privMu.Lock()
	g.privChats[key] = lastSeenEntry{direct: ok, fetchedAt: time.Now()}
	g.privMu.Unlock()
	return ok
}

// LocalUsers returns the distinct users connected to this node (for metrics).
func (g *Gateway) LocalUsers() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	seen := make(map[string]struct{})
	for c := range g.clients {
		seen[c.userID] = struct{}{}
	}
	return len(seen)
}

// RevokeSession closes every socket bound to the session on this node and
// publishes a revoke so the affected device (and any socket on another node)
// tears its connection down too.
func (g *Gateway) RevokeSession(ctx context.Context, sessionID string) {
	g.mu.RLock()
	var victims []*Client
	for c := range g.clients {
		if c.sessionID == sessionID {
			victims = append(victims, c)
		}
	}
	g.mu.RUnlock()
	for _, c := range victims {
		c.sendError("", rpc.ErrorCode_ERROR_CODE_UNAUTHORIZED, "session revoked")
		c.close()
	}
	// Fan out so sockets bound to the session on other nodes close as well.
	_ = g.publish(ctx, sessionChannel(sessionID), &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_Error{Error: &rpc.ServerError{
			Code:    rpc.ErrorCode_ERROR_CODE_UNAUTHORIZED,
			Message: "session revoked",
		}},
	})
}
