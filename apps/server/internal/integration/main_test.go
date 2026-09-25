//go:build integration

// Package integration exercises the store and service layers against the
// real dockerized PostgreSQL + Redis stack (docker-compose.yml). Tests skip
// cleanly when the infra is down. A dedicated `morse_test` database and Redis
// DB 15 are used so day-to-day dev data is never touched.
package integration

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/encoding/protojson"

	"morse/server/internal/auth"
	"morse/server/internal/chats"
	"morse/server/internal/config"
	"morse/server/internal/files"
	"morse/server/internal/folders"
	"morse/server/internal/messages"
	"morse/server/internal/observability"
	"morse/server/internal/presence"
	"morse/server/internal/rpc"
	"morse/server/internal/storage"
	"morse/server/internal/store"
	"morse/server/internal/typing"
	"morse/server/internal/users"
)

// Test-level constants; the development secrets must match .env.example.
const (
	testOTPSecret = "dev-only-otp-secret-0123456789abcdef"
	testJWTSecret = "dev-only-secret-change-me-0123456789abcdef"
	testCode      = "000000"
	dbName        = "morse_test"
	defaultDBURL  = "postgres://morse:morse@localhost:5432/morse?sslmode=disable"
	defaultRedis  = "redis://localhost:6379/15"
)

var (
	ctx = context.Background()

	// globalTestEnv is nil when infra is unreachable; every test gates on it.
	globalTestEnv *testEnv
)

// testEnv bundles every composed dependency one test can use.
type testEnv struct {
	db      *store.DB
	rdb     *redis.Client
	metrics *observability.Metrics

	users    *users.Service
	presence *presence.Service
	typing   *typing.Service
	chats    *chats.Service
	messages *messages.Service
	folders  *folders.Service
	auth     *auth.AuthService

	// files is non-nil only when MinIO is reachable; media tests gate on it.
	files *files.Service
}

func TestMain(m *testing.M) {
	if t := setup(); t != nil {
		globalTestEnv = t
		code := m.Run()
		t.db.Close()
		t.rdb.Close()
		os.Exit(code)
	}
	fmt.Println("integration: PostgreSQL/Redis unreachable; skipping integration suite")
	os.Exit(0)
}

// setup dials PG + Redis, provisions morse_test, and composes the services.
func setup() *testEnv {
	pgURL := getenv("MOSSE_DATABASE_URL", defaultDBURL)
	redisURL := getenv("MOSSE_REDIS_URL", defaultRedis)

	testURL, err := ensureDatabase(pgURL)
	if err != nil {
		return nil
	}

	db, err := store.Open(ctx, testURL)
	if err != nil {
		return nil
	}
	if err := db.Migrate(ctx); err != nil {
		db.Close()
		return nil
	}

	addr, err := redisAddr(redisURL)
	if err != nil {
		db.Close()
		return nil
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	if err := rdb.Ping(ctx).Err(); err != nil {
		db.Close()
		return nil
	}
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		db.Close()
		return nil
	}

	metrics := observability.NewMetrics()
	usersSvc := users.New(db)
	presenceSvc := presence.New(rdb)

	// Object storage is optional for most integration tests: media tests skip
	// unless MinIO is reachable, everything else runs without it. The resolver
	// passed to messages falls back to a stub that rejects media references.
	filesSvc, medres := openFilesOrStub(db)
	return &testEnv{
		db:       db,
		rdb:      rdb,
		metrics:  metrics,
		users:    usersSvc,
		presence: presenceSvc,
		files:    filesSvc,
		typing:   typing.New(rdb),
		chats:    chats.New(db, usersSvc, presenceSvc),
		messages: messages.New(db, metrics, medres),
		folders:  folders.New(db),
		auth: auth.New(db, rdb, &config.Config{
			AppEnv:          "test",
			JWTSecret:       []byte(testJWTSecret),
			OTPHMACSecret:   []byte(testOTPSecret),
			AccessTokenTTL:  15 * time.Minute,
			RefreshTokenTTL: 24 * time.Hour,
			OTPDevPrint:     false,
		}, metrics, usersSvc),
	}
}

// openFilesOrStub returns a real files service when MinIO is up, otherwise a
// stub resolver so constructing messages never blocks on storage.
func openFilesOrStub(db *store.DB) (*files.Service, messages.MediaResolver) {
	bucket, err := storage.Open(ctx, config.S3{
		Endpoint:  "localhost:9000",
		AccessKey: "minioadmin",
		SecretKey: "minioadmin",
		Bucket:    "morse-media",
		Region:    "us-east-1",
	})
	if err == nil {
		return files.New(db, bucket, 25<<20), files.New(db, bucket, 25<<20)
	}
	return nil, noopMedia{}
}

type noopMedia struct{}

func (noopMedia) Resolve(context.Context, string, string) (*rpc.File, error) {
	return nil, messages.ErrNotFound
}

// ensureDatabase connects to the parent server and provisions morse_test.
func ensureDatabase(pgURL string) (string, error) {
	u, err := url.Parse(pgURL)
	if err != nil {
		return "", err
	}
	parent := *u
	parent.Path = "/postgres"

	if u.Path == "/"+dbName {
		return pgURL, nil
	}

	conn, err := pgx.Connect(ctx, parent.String())
	if err != nil {
		return "", err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "create database "+dbName); err != nil {
		var pgErr *pgconn.PgError
		if !(errors.As(err, &pgErr) && pgErr.Code == "42P04") {
			return "", err
		}
	}
	u.Path = "/" + dbName
	return u.String(), nil
}

// newUser mints a throwaway user with a unique principal.
func (e *testEnv) newUser(t *testing.T) *store.User {
	t.Helper()
	mail := fmt.Sprintf("it_%s@morse.test", uuid.NewString()[:12])
	u, err := e.db.CreateUser(ctx, "it_"+uuid.NewString()[:10], "It user", mail, "")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return u
}

// newDirect creates a fresh 1:1 between A and B and returns its id.
func (e *testEnv) newDirect(t *testing.T, a, b *store.User) string {
	t.Helper()
	chat, _, err := e.db.GetOrCreateDirect(ctx, a.ID, b.ID)
	if err != nil {
		t.Fatalf("GetOrCreateDirect: %v", err)
	}
	return chat.ID
}

// textReq builds a valid wire send request.
func textReq(chatID, clientID, text string) *rpc.SendMessage {
	return &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: clientID,
		Content: &rpc.MessageContent{
			Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: text}},
		},
	}
}

// contentBytes marshals a text message to the jsonb payload the store expects.
func contentBytes(text string) []byte {
	b, _ := protojson.Marshal(&rpc.MessageContent{
		Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: text}},
	})
	return b
}

// issueCode inserts a login code for destination with the known test code.
func (e *testEnv) issueCode(t *testing.T, destination string) {
	t.Helper()
	if err := e.db.InsertLoginCode(ctx, destination, "email", hmacFor(testCode), 10*time.Minute); err != nil {
		t.Fatalf("InsertLoginCode: %v", err)
	}
}

// hmacFor fingerprints a code exactly like the auth service does.
func hmacFor(code string) string {
	mac := hmac.New(sha256.New, []byte(testOTPSecret))
	mac.Write([]byte(code))
	return hex.EncodeToString(mac.Sum(nil))
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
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

func infra(t *testing.T) *testEnv {
	t.Helper()
	if globalTestEnv == nil {
		t.Skip("PostgreSQL/Redis unreachable: run docker compose up -d and retry")
	}
	return globalTestEnv
}
