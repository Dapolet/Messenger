//go:build e2e

// Package e2e exercises the full Bloom stack in-process (real store + real
// Redis + real gateway + real HTTP router) over an ephemeral httptest server.
// It reuses the docker-compose infrastructure and skips when it is down.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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

	"morse/server/internal/auth"
	"morse/server/internal/chats"
	"morse/server/internal/config"
	"morse/server/internal/files"
	"morse/server/internal/folders"
	"morse/server/internal/httpserver"
	"morse/server/internal/messages"
	"morse/server/internal/observability"
	"morse/server/internal/presence"
	"morse/server/internal/push"
	"morse/server/internal/rpc"
	"morse/server/internal/storage"
	"morse/server/internal/store"
	syncpkg "morse/server/internal/sync"
	"morse/server/internal/typing"
	"morse/server/internal/users"
	"morse/server/internal/wsgateway"
)

const (
	e2eDB      = "morse_e2e"
	otpSecret  = "dev-only-otp-secret-0123456789abcdef"
	jwtSecret  = "dev-only-secret-change-me-0123456789abcdef"
	clientAddr = "198.51.100.7"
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

// start boots the composition once and skips the test when infra is down.
func start(t *testing.T) *stack {
	t.Helper()
	if !infraOK {
		t.Skip("docker compose infra not reachable")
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

	addr, err := redisAddr(redisDsn)
	if err != nil {
		t.Fatalf("redis addr: %v", err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr, DB: 15})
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

	// MinIO is part of the compose stack; a missing bucket fails the suite so
	// the media paths are always exercised, never skipped.
	bucket, err := storage.Open(ctx, config.S3{
		Endpoint:  "localhost:9000",
		AccessKey: "minioadmin",
		SecretKey: "minioadmin",
		Bucket:    "morse-media",
		Region:    "us-east-1",
	})
	if err != nil {
		t.Fatalf("minio: %v", err)
	}
	filesSvc := files.New(db, bucket, 25<<20)
	msgSvc := messages.New(db, metrics, filesSvc)
	chatsSvc := chats.New(db, usersSvc, presenceSvc)

	authSvc := auth.New(db, rdb, &config.Config{
		AppEnv:          "test",
		JWTSecret:       []byte(jwtSecret),
		OTPHMACSecret:   []byte(otpSecret),
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 24 * time.Hour,
		OTPDevPrint:     true,
	}, metrics, usersSvc)

	logger := slog.Default()
	gateway := wsgateway.New(logger, rdb, db, metrics, authSvc, chatsSvc, msgSvc, presenceSvc, typingSvc, syncSvc, usersSvc)
	gateway.Start()

	vapidPub, vapidPriv, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatalf("generate vapid keys: %v", err)
	}
	pushSvc := push.New(db, presenceSvc, metrics, &config.Config{
		VAPIDPublicKey:  vapidPub,
		VAPIDPrivateKey: vapidPriv,
		VAPIDSubject:    "mailto:e2e@morse.local",
	}, logger)
	gateway.SetPush(pushSvc)

	foldersSvc := folders.New(db)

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
	pg := getenv("MOSSE_DATABASE_URL", "postgres://morse:morse@localhost:5432/morse?sslmode=disable")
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

	redisDsn = getenv("MOSSE_REDIS_URL", "redis://localhost:6379/15")
	addr, err := redisAddr(redisDsn)
	if err != nil {
		return err
	}
	probe := redis.NewClient(&redis.Options{Addr: addr, DB: 15})
	defer probe.Close()
	return probe.Ping(ctx).Err()
}

func redisAddr(redisURL string) (string, error) {
	if !strings.Contains(redisURL, "://") {
		return redisURL, nil
	}
	u, err := url.Parse(redisURL)
	if err != nil {
		return "", err
	}
	return u.Host, nil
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
}

func (s *stack) dial(t *testing.T, token string) *wsClient {
	t.Helper()
	addr := strings.TrimPrefix(s.srv.URL, "http")
	u := "ws://" + strings.TrimPrefix(addr, "://") + "/v1/ws?token=" + url.QueryEscape(token)
	conn, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		HTTPHeader: http.Header{"X-Forwarded-For": []string{clientAddr}},
	})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	c := &wsClient{conn: conn, in: make(chan *rpc.ServerEnvelope, 512), done: make(chan struct{}), t: t}
	go c.readLoop()
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "e2e teardown") })
	return c
}

func (c *wsClient) readLoop() {
	defer close(c.done)
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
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

func (c *wsClient) send(env *rpc.ClientEnvelope) {
	c.t.Helper()
	b, err := proto.Marshal(env)
	if err != nil {
		c.t.Fatalf("marshal client envelope: %v", err)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.conn.Write(wctx, websocket.MessageBinary, b); err != nil {
		c.t.Fatalf("ws write: %v", err)
	}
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
