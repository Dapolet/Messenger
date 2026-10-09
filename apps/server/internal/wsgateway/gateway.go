package wsgateway

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"

	"bloom/server/internal/auth"
	"bloom/server/internal/chats"
	"bloom/server/internal/config"
	"bloom/server/internal/messages"
	"bloom/server/internal/observability"
	"bloom/server/internal/presence"
	pushsvc "bloom/server/internal/push"
	"bloom/server/internal/ratelimit"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
	internalSync "bloom/server/internal/sync"
	"bloom/server/internal/typing"
	"bloom/server/internal/users"
)

// Gateway is the per-node realtime endpoint. It is stateless: all cross-node
// delivery travels through Redis pub/sub and is fanned out to every local
// socket via classifyChannel.
type Gateway struct {
	logger   *slog.Logger
	cfg      *config.Config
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

	// wsLimiter bounds upgrade attempts per client address so the (cheap)
	// handshake path cannot be used to hammer token validation or spin up
	// unbounded sockets.
	wsLimiter *ratelimit.Limiter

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

// New wires the gateway with the service composition used by cmd/api. cfg feeds
// the handshake rate limit and the production Origin allowlist; rdb is shared
// with the auth service so session liveness and the per-IP limits are one view
// of Redis.
func New(logger *slog.Logger, cfg *config.Config, rdb *redis.Client, db *store.DB,
	metrics *observability.Metrics, authSvc *auth.AuthService,
	chatsSvc *chats.Service, messagesSvc *messages.Service,
	presenceSvc *presence.Service, typingSvc *typing.Service,
	syncSvc *internalSync.Detector, usersSvc *users.Service,
) *Gateway {

	return &Gateway{
		logger:     logger,
		cfg:        cfg,
		rdb:        rdb,
		db:         db,
		metrics:    metrics,
		auth:       authSvc,
		chats:      chatsSvc,
		messages:   messagesSvc,
		presence:   presenceSvc,
		typing:     typingSvc,
		sync:       syncSvc,
		users:      usersSvc,
		wsLimiter:  ratelimit.New(rdb, "ws", cfg.WSHandshakeLimit, time.Minute),
		clients:    make(map[*Client]struct{}),
		subbed:     make(map[string]struct{}),
		privChats:  make(map[string]lastSeenEntry),
	}
}

// wsPrefix is the Sec-WebSocket-Protocol subprotocol that carries the access
// token ("bloom.auth.<jwt>"). The token used to ride in the query string, where
// nginx, HAProxy and every access-log collector record it verbatim; the
// subprotocol is negotiated only on the upgrade and is not part of the request
// line or the URL field most log formats emit.
const wsPrefix = "bloom.auth."

// wsToken extracts the access token offered as a Sec-WebSocket-Protocol
// subprotocol, tolerating a list (a client may offer other protocols too).
func wsToken(r *http.Request) string {
	for _, v := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, sp := range strings.Split(v, ",") {
			if t, ok := strings.CutPrefix(strings.TrimSpace(sp), wsPrefix); ok {
				return t
			}
		}
	}
	return ""
}

func wsSubprotocol(token string) string { return wsPrefix + token }

// wsOriginPatterns converts the CORS allowlist into the host patterns the
// websocket library matches an Origin header against (it compares `host`, not
// the full origin, so the scheme is stripped). Browsers always send Origin on a
// WebSocket upgrade; desktop clients commonly send none, and authenticateOrigin
// admits an absent Origin -- which is safe for a credentialed endpoint because
// a cross-site *browser* request cannot omit it.
//
// Production cannot reach here with an empty list (config.validateProduction
// refuses the boot); outside production the origin is unchecked by the same
// permissive rule the HTTP CORS reflection uses.
func (g *Gateway) wsOriginPatterns() []string {
	out := make([]string, 0, len(g.cfg.CORSOrigins))
	for _, o := range g.cfg.CORSOrigins {
		if u, err := url.Parse(o); err == nil && u.Host != "" {
			out = append(out, u.Host)
			continue
		}
		out = append(out, strings.Trim(o, "/"))
	}
	return out
}

// HandleWS upgrades an authenticated request into a Client connection.

// Start eagerly opens the Redis pub/sub connection so the fan-out loop is
// ready before the first socket arrives, and subscribes to the control channel
// so this node can act on revocations decided elsewhere.
func (g *Gateway) Start() {
	ctx := context.Background()
	g.psOnce.Do(func() {
		g.ps = g.rdb.Subscribe(ctx)
		// Bounded: this runs during boot, and an unreachable Redis must not turn
		// into a hang. A missed control subscription degrades to the reaper as the
		// revocation backstop, which is exactly what it is there for.
		sctx, cancelSub := context.WithTimeout(ctx, 5*time.Second)
		if err := g.ps.Subscribe(sctx, controlChannel); err != nil {
			g.logger.Warn("ws: control subscribe failed", "error", err)
		} else if err := g.ps.Ping(sctx); err != nil {
			g.logger.Warn("ws: control subscribe confirm failed", "error", err)
		}
		cancelSub()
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
	// One identity feeds every per-IP ceiling: the handshake limiter below and
	// the auth service's OTP limits share Config.ClientIP, so a caller cannot
	// mint a fresh budget for the websocket by varying a header the REST side
	// would not believe.
	ip := g.cfg.ClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"))
	if ok, _, err := g.wsLimiter.Allow(r.Context(), ip); err != nil {
		g.logger.Warn("ws: handshake rate limit check failed", "error", err)
	} else if !ok {
		http.Error(w, "handshake rate limit exceeded", http.StatusTooManyRequests)
		return
	}

	token := wsToken(r)
	if token == "" {
		http.Error(w, "missing token", http.StatusUnauthorized)
		return
	}
	claims, err := g.auth.ParseAccessToken(token)
	if err != nil {
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	// The JWT alone says the token was signed by us; liveness is a separate
	// property and must be checked on the socket too, or a revoked session
	// stays able to connect until the access token expires. This mirrors the
	// requireAuth middleware on the REST side.
	uid, err := g.auth.ResolveSession(r.Context(), claims.SessionID)
	if err != nil {
		http.Error(w, "session revoked", http.StatusUnauthorized)
		return
	}

	// The socket must outlive the HTTP request: net/http cancels r.Context()
	// as soon as the handler returns, so derive from Background instead.
	ctx, cancel := context.WithCancel(context.Background())

	opts := &websocket.AcceptOptions{
		// Echo the negotiated subprotocol so the browser and the Go client see
		// an unambiguous agreement rather than a silent no-pick.
		Subprotocols: []string{wsSubprotocol(token)},
	}
	if g.cfg.AppEnv == "production" {
		// TLS terminates at the reverse proxy; the Origin allowlist is the
		// cross-site check that replaces the old blanket InsecureSkipVerify.
		opts.OriginPatterns = g.wsOriginPatterns()
	} else {
		// One-box dev: desktop clients send no Origin, and the browser build on
		// localhost:5173 is not in any allowlist yet.
		opts.InsecureSkipVerify = true
	}
	conn, err := websocket.Accept(w, r, opts)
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
		sessionID:    claims.SessionID,
		ip:           ip,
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
	g.logger.Info("ws connected", "user", uid, "session", claims.SessionID, "ip", ip)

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
	g.refreshActiveUsersLocked()
	g.mu.Unlock()
}

// refreshActiveUsersLocked republishes the distinct-user gauge from the local
// client set. It runs under g.mu and is O(connections), which is why it is
// called on connect and disconnect rather than sampled on a timer.
//
// The gauge counts users, not sockets: one user on a phone and a laptop is one
// active user, and a dashboard reading it as "people" is what it is for.
func (g *Gateway) refreshActiveUsersLocked() {
	users := make(map[string]struct{}, len(g.clients))
	for c := range g.clients {
		users[c.userID] = struct{}{}
	}
	g.metrics.WSActiveUsers.Set(float64(len(users)))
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
	g.refreshActiveUsersLocked()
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
	defer g.subMu.Unlock()
	if _, ok := g.subbed[channel]; ok {
		return
	}
	if err := g.ps.Subscribe(ctx, channel); err != nil {
		// Without a subscription the channel's fan-out is silently lost for this
		// node, so the publish that follows has to be reported rather than
		// shrugged off.
		g.logger.Warn("ws: subscribe failed", "channel", channel, "error", err)
		return
	}
	// ps.Subscribe only queues the SUBSCRIBE command; it does not wait for Redis
	// to confirm it. Publishing immediately afterwards can therefore overtake the
	// subscription and drop the message. Ping goes out on the same connection and
	// blocks until Redis answers, so by the time it returns the subscription is
	// active and the next publish cannot race it.
	if err := g.ps.Ping(ctx); err != nil {
		g.logger.Warn("ws: subscribe confirm failed", "channel", channel, "error", err)
		return
	}
	g.subbed[channel] = struct{}{}
}

func (g *Gateway) pubsubLoop() {
	ch := g.ps.Channel()
	for msg := range ch {
		kind, id := classifyChannel(msg.Channel)
		if kind == ChannelControl {
			// Node-to-node invalidation: applied here and never forwarded, so no
			// socket ever sees a revocation payload.
			g.handleRevocation([]byte(msg.Payload))
			continue
		}
		var env rpc.ServerEnvelope
		if err := proto.Unmarshal([]byte(msg.Payload), &env); err != nil {
			g.logger.Warn("ws: fanout unmarshal failed", "error", err)
			continue
		}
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
