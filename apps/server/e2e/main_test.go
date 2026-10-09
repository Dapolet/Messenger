//go:build e2e

// Package e2e exercises the full Bloom stack in-process (real store + real
// Redis + real gateway + real HTTP router) over an ephemeral httptest server.
// It reuses the infra/docker-compose.yml stack and skips when it is down.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"

	"bloom/server/internal/auth"
	"bloom/server/internal/bots"
	"bloom/server/internal/chats"
	"bloom/server/internal/config"
	"bloom/server/internal/files"
	"bloom/server/internal/folders"
	"bloom/server/internal/httpserver"
	"bloom/server/internal/messages"
	"bloom/server/internal/observability"
	"bloom/server/internal/presence"
	"bloom/server/internal/push"
	"bloom/server/internal/rpc"
	"bloom/server/internal/storage"
	"bloom/server/internal/store"
	syncpkg "bloom/server/internal/sync"
	"bloom/server/internal/typing"
	"bloom/server/internal/users"
	"bloom/server/internal/wsgateway"
)

const (
	e2eDB      = "bloom_e2e"
	otpSecret  = "dev-only-otp-secret-0123456789abcdef"
	jwtSecret  = "dev-only-secret-change-me-0123456789abcdef"
	clientAddr = "198.51.100.7"
	// redisDBDefault keeps the suite off the database a developer's running app
	// uses (DB 0), because the suite FLUSHes whatever it connects to. A
	// BLOOM_REDIS_URL that names a database explicitly overrides this.
	redisDBDefault = 15
)

var ctx = context.Background()

var (
	infraURL string
	redisDsn string
	infraOK  bool

	otpRecorder = &logRecorder{codes: map[string]string{}}
)

// stack is a running in-process deployment.
type stack struct {
	srv *httptest.Server
	gw  *wsgateway.Gateway
	db  *store.DB
	rdb *redis.Client
}

func init() {
	slog.SetDefault(slog.New(newSpliceHandler(otpRecorder)))
	// This package assembles its own config -- prepareInfra opens the bucket
	// with an explicit config.S3 and reads BLOOM_DATABASE_URL directly -- so
	// config.Load never runs and the checkout's .env would not apply. A
	// malformed file is fatal even though missing infrastructure is not: absent
	// infra skips the suite honestly, whereas a silently ignored file would run
	// it against development defaults and report a pass that proved nothing.
	if err := config.LoadEnvFile(); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: %v\n", err)
		os.Exit(1)
	}
	if err := prepareInfra(); err != nil {
		slog.Warn("e2e: infra unavailable", "error", err)
		infraOK = false
		return
	}
	infraOK = true
}

func newSpliceHandler(rec *logRecorder) *spliceHandler {
	return &spliceHandler{next: slog.NewTextHandler(os.Stderr, nil), rec: rec}
}

// start boots the composition once. A build-tagged run exists to exercise the
// real HTTP/WS stack, so with the infrastructure down it has tested nothing;
// skipping made `go test -tags e2e` exit 0, which is indistinguishable from green
// in CI. Fail instead, unless a caller opts into skipping.
func start(t *testing.T) *stack {
	t.Helper()
	if !infraOK {
		if os.Getenv("BLOOM_SKIP_WITHOUT_INFRA") == "1" {
			t.Skip("docker compose infra not reachable")
		}
		t.Fatalf("docker compose infra not reachable " +
			"(set BLOOM_SKIP_WITHOUT_INFRA=1 to skip instead of failing)")
	}
	return boot(t)
}

func boot(t *testing.T) *stack {
	t.Helper()

	db, err := store.Open(ctx, infraURL)
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rAddr, rDB, err := redisTarget(redisDsn)
	if err != nil {
		t.Fatalf("redis target: %v", err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: rAddr, DB: rDB})
	if err := rdb.Ping(ctx).Err(); err != nil {
		t.Fatalf("redis ping: %v", err)
	}
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		t.Fatalf("redis flush: %v", err)
	}

	metrics := observability.NewMetrics()
	checker := observability.NewChecker(
		func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		func(ctx context.Context) error { return db.Ping(ctx) },
	)

	usersSvc := users.New(db)
	presenceSvc := presence.New(rdb)
	typingSvc := typing.New(rdb)
	syncSvc := syncpkg.New(db)

	// Object storage is part of the compose stack; a missing bucket fails the
	// suite so the media paths are always exercised, never skipped.
	bucket, err := storage.Open(ctx, config.S3{
		// Was hardcoded, which silently pointed the suite at whatever happens to
		// own port 9000 on the machine -- in this repo's own compose stack that
		// is a different project's MinIO, not Bloom's. The keys are overridden
		// here to match the dedicated stack's own defaults.
		Endpoint:  getenv("BLOOM_S3_ENDPOINT", "localhost:9000"),
		AccessKey: getenv("BLOOM_S3_ACCESS_KEY", "minioadmin"),
		SecretKey: getenv("BLOOM_S3_SECRET_KEY", "minioadmin"),
		Bucket:    "bloom-media",
		Region:    "us-east-1",
	})
	if err != nil {
		t.Fatalf("minio: %v", err)
	}
	filesSvc := files.New(db, metrics, bucket, 25<<20)
	msgSvc := messages.New(db, metrics, filesSvc)
	chatsSvc := chats.New(db, usersSvc, presenceSvc)

	testCfg := &config.Config{
		AppEnv:          "test",
		JWTSecret:       []byte(jwtSecret),
		OTPHMACSecret:   []byte(otpSecret),
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
		OTPDevPrint:     true,
		// The suite dials the server over loopback and sets X-Forwarded-For to
		// give each test client its own identity. realIP only believes that
		// header from a configured proxy, so the simulated hop has to be
		// declared -- otherwise every client in the suite shares one address and
		// the per-IP OTP ceilings (10 per 10m) start failing unrelated tests.
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		// The whole suite shares one Redis and one simulated client address, so
		// the websocket handshake ceiling must not collide with the tests.
		// Keeping it far above any realistic test load is what lets the suite
		// assert the subprotocol/rate-limit plumbing without fighting it.
		WSHandshakeLimit: 100000,
	}
	authSvc := auth.New(db, rdb, testCfg, metrics, usersSvc)

	logger := slog.Default()
	gateway := wsgateway.New(logger, testCfg, rdb, db, metrics, authSvc, chatsSvc, msgSvc, presenceSvc, typingSvc, syncSvc, usersSvc)
	// Same wiring as cmd/api: revocation has to reach the gateway for a removed
	// member to stop being entitled the moment their access ends, rather than at
	// the gateway's next membership sweep.
	chatsSvc.SetRevoker(gateway)
	gateway.Start()

	vapidPub, vapidPriv, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("generate vapid keys: %v", err)
	}
	pushSvc := push.New(db, presenceSvc, metrics, &config.Config{
		VAPIDPublicKey:  vapidPub,
		VAPIDPrivateKey: vapidPriv,
		VAPIDSubject:    "mailto:e2e@bloom.local",
	}, logger)
	gateway.SetPush(pushSvc)

	foldersSvc := folders.New(db)
	// The same two links cmd/api closes between bots and messages: a bot needs a
	// way to send, and a slash command needs a way to reach the bots in the chat.
	// Both directions are required for the update queue to ever be fed.
	botSvc := bots.New(db, rdb, metrics)
	botSvc.SetSender(msgSvc)
	msgSvc.SetBotDispatcher(botSvc)
	t.Cleanup(botSvc.Stop)

	handler := httpserver.NewRouter(&httpserver.Deps{
		Config:   &config.Config{AppEnv: "test", MaxUploadBytes: 25 << 20},
		DB:       db,
		Metrics:  metrics,
		Checker:  checker,
		Auth:     authSvc,
		Users:    usersSvc,
		Chats:    chatsSvc,
		Messages: msgSvc,
		Files:    filesSvc,
		Folders:  foldersSvc,
		Gateway:  gateway,
		Push:     pushSvc,
		Bots:     botSvc,
	})
	srv := httptest.NewServer(handler)

	s := &stack{srv: srv, gw: gateway, db: db, rdb: rdb}
	t.Cleanup(s.shutdown)
	return s
}

func (s *stack) shutdown() {
	s.srv.Close()
	s.gw.Stop()
	_ = s.rdb.Close()
	s.db.Close()
}

func prepareInfra() error {
	pg := getenv("BLOOM_DATABASE_URL", "postgres://bloom:bloom@localhost:5432/bloom?sslmode=disable")
	u, err := url.Parse(pg)
	if err != nil {
		return err
	}
	parent := *u
	parent.Path = "/postgres"

	conn, err := pgx.Connect(ctx, parent.String())
	if err != nil {
		return err
	}
	defer conn.Close(ctx)

	if u.Path != "/"+e2eDB {
		// Provision the dedicated e2e database if it is missing.
		if _, err := conn.Exec(ctx, "create database "+e2eDB); err != nil {
			if pgErr, ok := err.(*pgconn.PgError); !ok || pgErr.Code != "42P04" {
				return err
			}
		}
		u.Path = "/" + e2eDB
	}
	infraURL = u.String()

	redisDsn = getenv("BLOOM_REDIS_URL", "redis://localhost:6379/"+strconv.Itoa(redisDBDefault))
	addr, db, err := redisTarget(redisDsn)
	if err != nil {
		return err
	}
	probe := redis.NewClient(&redis.Options{Addr: addr, DB: db})
	defer probe.Close()
	return probe.Ping(ctx).Err()
}

// redisTarget returns the address and the database number from a Redis URL.
//
// The database used to be hardcoded to 15, so BLOOM_REDIS_URL was authoritative
// for the host and silently ignored for the database: a caller who pointed the
// suite at a specific database got DB 15 anyway. It is now read from the URL.
//
// The default stays 15 rather than the URL-less 0 because the suite FLUSHes the
// database it connects to, and 0 is where a developer's running app keeps its
// sessions, pub/sub and rate-limit buckets. Isolating by default is deliberate.
func redisTarget(redisURL string) (addr string, db int, err error) {
	if !strings.Contains(redisURL, "://") {
		return redisURL, redisDBDefault, nil
	}
	u, err := url.Parse(redisURL)
	if err != nil {
		return "", 0, err
	}
	db = redisDBDefault
	if raw := strings.Trim(u.Path, "/"); raw != "" {
		n, cerr := strconv.Atoi(raw)
		if cerr != nil {
			return "", 0, fmt.Errorf("BLOOM_REDIS_URL: %q is not a database number", raw)
		}
		db = n
	}
	return u.Host, db, nil
}

// redisAddr is the address-only view, kept for call sites that do not care which
// database they are talking to.
func redisAddr(redisURL string) (string, error) {
	addr, _, err := redisTarget(redisURL)
	return addr, err
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// logRecorder captures the dev-print OTP codes the auth service logs.
type logRecorder struct {
	mu    sync.Mutex
	codes map[string]string
}

func (r *logRecorder) Handle(_ context.Context, rec slog.Record) error {
	if rec.Message != "auth: otp code" {
		return nil
	}
	var dest, code string
	rec.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "destination":
			dest, _ = a.Value.Any().(string)
		case "code":
			code, _ = a.Value.Any().(string)
		}
		return true
	})
	if dest != "" && code != "" {
		r.mu.Lock()
		r.codes[dest] = code
		r.mu.Unlock()
	}
	return nil
}

func (r *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *logRecorder) WithGroup(string) slog.Handler      { return r }
func (r *logRecorder) Enabled(context.Context, slog.Level) bool {
	return true
}

func otpCode(dest string) string {
	otpRecorder.mu.Lock()
	defer otpRecorder.mu.Unlock()
	return otpRecorder.codes[dest]
}

// spliceHandler forwards every record to next while letting rec capture the
// auth dev-print lines.
type spliceHandler struct {
	next slog.Handler
	rec  *logRecorder
}

func (s *spliceHandler) Handle(ctx context.Context, rec slog.Record) error {
	_ = s.rec.Handle(ctx, rec)
	return s.next.Handle(ctx, rec)
}
func (s *spliceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &spliceHandler{next: s.next.WithAttrs(attrs), rec: s.rec}
}
func (s *spliceHandler) WithGroup(name string) slog.Handler {
	return &spliceHandler{next: s.next.WithGroup(name), rec: s.rec}
}
func (s *spliceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return s.next.Enabled(ctx, level)
}

// ---- REST helpers ----

type authResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	User         struct {
		ID string `json:"id"`
	} `json:"user"`
}

func (s *stack) request(t *testing.T, method, path, token string, body any) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, s.srv.URL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", clientAddr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return res
}

func decodeJSON(t *testing.T, res *http.Response, out any) {
	t.Helper()
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if res.StatusCode >= 400 {
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("unmarshal %q: %v", body, err)
	}
}

// signUp runs request-code + verify-code over the wire, recovering the code
// from the dev-log recorder exactly like a real client in development mode.
func (s *stack) signUp(t *testing.T, dest, device string) authResponse {
	t.Helper()
	res := s.request(t, "POST", "/v1/auth/request-code", "", map[string]string{
		"destination": dest, "kind": "email",
	})
	decodeJSON(t, res, &struct{}{})

	code := otpCode(dest)
	if code == "" {
		t.Fatalf("no otp code recorded for %s", dest)
	}

	res = s.request(t, "POST", "/v1/auth/verify-code", "", map[string]any{
		"destination": dest, "kind": "email", "code": code,
		"device": map[string]string{"name": device, "platform": "e2e", "user_agent": "e2e"},
	})
	var ar authResponse
	decodeJSON(t, res, &ar)
	if ar.AccessToken == "" || ar.RefreshToken == "" || ar.User.ID == "" {
		t.Fatalf("verify-code returned incomplete auth: %+v", ar)
	}
	return ar
}

func (s *stack) startDirect(t *testing.T, token, peerID string) string {
	t.Helper()
	res := s.request(t, "POST", "/v1/chats/direct", token, map[string]string{"user_id": peerID})
	var dto struct {
		ID string `json:"id"`
	}
	decodeJSON(t, res, &dto)
	if dto.ID == "" {
		t.Fatalf("startDirect returned empty chat id")
	}
	return dto.ID
}

// ---- websocket peer ----

type wsClient struct {
	conn *websocket.Conn
	in   chan *rpc.ServerEnvelope
	done chan struct{}
	t    *testing.T

	// closed carries the status the server closed the socket with. Read errors
	// are otherwise swallowed by readLoop, which makes a server-initiated close
	// indistinguishable from a network drop -- and the two carry very different
	// meanings here: 1001 Going Away is routine, 4003 ChatIDsRevoked is the
	// server revoking a conversation, and 1006 is a bug.
	closed   chan closeInfo
	closeErr closeInfo
}

type closeInfo struct {
	code   websocket.StatusCode
	reason string
}

func (s *stack) dial(t *testing.T, token string) *wsClient {
	t.Helper()
	addr := strings.TrimPrefix(s.srv.URL, "http")
	u := "ws://" + strings.TrimPrefix(addr, "://") + "/v1/ws"
	conn, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		// The token travels as the Sec-WebSocket-Protocol subprotocol, never in
		// the URL: the query string used to carry it and any proxy on the path
		// kept it in its access logs. Must match wsgateway.wsPrefix.
		Subprotocols: []string{"bloom.auth." + token},
		HTTPHeader:   http.Header{"X-Forwarded-For": []string{clientAddr}},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	c := &wsClient{conn: conn, in: make(chan *rpc.ServerEnvelope, 512), done: make(chan struct{}), t: t, closed: make(chan closeInfo, 1)}
	go c.readLoop()
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "e2e teardown") })
	return c
}

func (c *wsClient) readLoop() {
	defer close(c.done)
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			// Record why the read failed before giving up. CloseStatus maps a
			// clean close frame to its code and a peer that vanished without one
			// to 1006, which is the distinction these tests care about.
			c.closeErr = closeInfo{code: websocket.CloseStatus(err), reason: err.Error()}
			select {
			case c.closed <- c.closeErr:
			default:
			}
			return
		}
		var env rpc.ServerEnvelope
		if proto.Unmarshal(data, &env) != nil {
			continue
		}
		select {
		case c.in <- &env:
		default:
		}
	}
}

// awaitClose waits for the server to close the socket and reports the status.
//
// A client-side teardown is deliberately not treated as a pass: the cleanup
// registered by dial closes the conn, and a test that merely asserted "the
// socket is closed" would be asserting its own cleanup ran.
func (c *wsClient) awaitClose(timeout time.Duration) closeInfo {
	c.t.Helper()
	select {
	case info := <-c.closed:
		return info
	case <-time.After(timeout):
		c.t.Fatalf("socket was not closed within %v", timeout)
		return closeInfo{}
	}
}

// isClosedOrClosing reports whether the socket has already been torn down, either
// because the server closed it or because the close is in flight.
func (c *wsClient) isClosedOrClosing() bool {
	select {
	case <-c.closed:
		return true
	case <-c.done:
		return true
	default:
		return false
	}
}

// expectOpen fails if the socket has already been closed by the server.
func (c *wsClient) expectOpen() {
	c.t.Helper()
	select {
	case info := <-c.closed:
		c.t.Fatalf("socket closed unexpectedly with code %d (%s)", info.code, info.reason)
	default:
	}
}

// awaitHello blocks until the server's Hello envelope arrives, which it sends
// immediately after registering the client.
//
// This is the only reliable "the server knows about this socket" signal. A dial
// returning is not: the client can be connected while the server is still inside
// HandleWS, and until g.register(c) has run the socket is invisible to every
// server-side structure -- including the membership reaper. Tests that depend on
// a sweep finding a socket must wait for the Hello, or they race the handshake.
func (c *wsClient) awaitHello(timeout time.Duration) {
	c.t.Helper()
	if c.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, timeout) == nil {
		c.t.Fatal("timed out waiting for the server Hello envelope")
	}
}

func (c *wsClient) send(env *rpc.ClientEnvelope) {
	c.t.Helper()
	if err := c.trySend(env); err != nil {
		c.t.Fatalf("ws write: %v", err)
	}
}

// trySend marshals and writes a client envelope without failing the test.
// TestRemovedMemberCannotPublish must write through a socket the server is
// actively closing, where a write failure is the expected outcome rather than a
// defect, so it uses this to keep the race from becoming a crash.
func (c *wsClient) trySend(env *rpc.ClientEnvelope) error {
	b, err := proto.Marshal(env)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageBinary, b)
}

// receive returns the next envelope matching subkind, skipping any others.
func (c *wsClient) receive(pred func(*rpc.ServerEnvelope) bool, timeout time.Duration) *rpc.ServerEnvelope {
	c.t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case env := <-c.in:
			if pred == nil || pred(env) {
				return env
			}
		case <-ctx.Done():
			return nil
		case <-deadline.C:
			return nil
		}
	}
}

// expectError waits for the specific error envelope.
func (c *wsClient) expectError(timeout time.Duration) *rpc.ServerError {
	c.t.Helper()
	env := c.receive(func(env *rpc.ServerEnvelope) bool {
		return env.GetError() != nil
	}, timeout)
	if env == nil || env.GetError() == nil {
		c.t.Fatal("timed out waiting for error envelope")
	}
	return env.GetError()
}

func ackOf(env *rpc.ServerEnvelope) *rpc.Ack {
	if env == nil {
		return nil
	}
	return env.GetAck()
}
