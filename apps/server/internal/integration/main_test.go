//go:build integration

// Package integration exercises the store and service layers against the
// real dockerized PostgreSQL + Redis stack (infra/docker-compose.yml). A
// dedicated `bloom_test` database and Redis DB 15 are used so day-to-day dev
// data is never touched.
//
// The suite skips only when the stack itself is unreachable. It fails loudly
// when the stack is up but the schema does not apply or the services do not
// compose — see TestMain, because "ran nothing and exited 0" is the failure mode
// that makes a suite worthless.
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

	"bloom/server/internal/audit"
	"bloom/server/internal/auth"
	"bloom/server/internal/bots"
	"bloom/server/internal/chats"
	"bloom/server/internal/config"
	"bloom/server/internal/files"
	"bloom/server/internal/folders"
	"bloom/server/internal/messages"
	"bloom/server/internal/observability"
	"bloom/server/internal/presence"
	"bloom/server/internal/rpc"
	"bloom/server/internal/storage"
	"bloom/server/internal/store"
	"bloom/server/internal/typing"
	"bloom/server/internal/users"
)

// Test-level constants; the development secrets must match .env.example.
const (
	testOTPSecret = "dev-only-otp-secret-0123456789abcdef"
	testJWTSecret = "dev-only-secret-change-me-0123456789abcdef"
	testCode      = "000000"
	dbName        = "bloom_test"
	defaultDBURL  = "postgres://bloom:bloom@localhost:5432/bloom?sslmode=disable"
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
	audit    *audit.Service
	bots     *bots.Service

	// files is non-nil only when MinIO is reachable; media tests gate on it.
	files *files.Service
}

// errInfraUnreachable marks a failure to reach the dockerized stack, as opposed
// to a failure of our own setup. Only the former is a legitimate reason to skip:
// see TestMain.
var errInfraUnreachable = errors.New("infra unreachable")

// TestMain runs the suite against the real stack, and distinguishes two ways
// that can go wrong.
//
// The stack being down is a legitimate skip — a developer without Docker should
// get a green run of the rest of the repo plus a line saying why. Anything else,
// most importantly a migration that does not apply, is a real failure and exits
// non-zero.
//
// That distinction is the entire point of this function. When every setup
// failure skipped, one bad migration took the whole suite out of the run while
// still exiting 0 and printing "ok" — indistinguishable from passing, and
// visible only to someone reading the log. A suite that cannot test the thing
// it exists to test must not report success.
func TestMain(m *testing.M) {
	// The harness assembles its own config -- it opens the bucket with an
	// explicit config.S3 and reads BLOOM_DATABASE_URL directly -- so it never
	// reaches config.Load, and the checkout's .env has to be applied explicitly
	// or the object-store credentials in it would never reach the suite. A
	// malformed file is fatal here for the same reason a failed setup is: the
	// suite would otherwise fall back to development defaults and report a pass
	// that tested nothing.
	if err := config.LoadEnvFile(); err != nil {
		fmt.Fprintf(os.Stderr, "integration: %v\n", err)
		os.Exit(1)
	}
	env, err := setup()
	switch {
	case errors.Is(err, errInfraUnreachable):
		fmt.Printf("integration: %v; skipping suite (run `docker compose up -d`)\n", err)
		os.Exit(0)
	case err != nil:
		fmt.Fprintf(os.Stderr, "integration: setup failed: %v\n", err)
		os.Exit(1)
	}
	globalTestEnv = env
	code := m.Run()
	env.db.Close()
	env.rdb.Close()
	os.Exit(code)
}

// infraErr wraps err as an unreachable-infra failure, keeping the underlying
// message so the skip line says what was actually unreachable.
func infraErr(err error) error {
	return fmt.Errorf("%w: %v", errInfraUnreachable, err)
}

// setup dials PG + Redis, provisions bloom_test, and composes the services.
//
// Failures up to and including the Redis handshake are reported as
// errInfraUnreachable. Migrate and everything after it are reported as-is: by
// then the stack has answered, so a failure is ours, and the caller must not
// treat it as a reason to skip.
func setup() (*testEnv, error) {
	pgURL := getenv("BLOOM_DATABASE_URL", defaultDBURL)
	redisURL := getenv("BLOOM_REDIS_URL", defaultRedis)

	testURL, err := ensureDatabase(pgURL)
	if err != nil {
		return nil, infraErr(fmt.Errorf("postgres: %w", err))
	}

	db, err := store.Open(ctx, testURL)
	if err != nil {
		return nil, infraErr(fmt.Errorf("postgres: %w", err))
	}
	if err := db.Migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}

	addr, err := redisAddr(redisURL)
	if err != nil {
		db.Close()
		return nil, infraErr(fmt.Errorf("redis address %q: %w", redisURL, err))
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	if err := rdb.Ping(ctx).Err(); err != nil {
		db.Close()
		rdb.Close()
		return nil, infraErr(fmt.Errorf("redis at %s: %w", addr, err))
	}
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		db.Close()
		rdb.Close()
		return nil, infraErr(fmt.Errorf("redis flush at %s: %w", addr, err))
	}

	metrics := observability.NewMetrics()
	usersSvc := users.New(db)
	presenceSvc := presence.New(rdb)

	// Object storage is optional for most integration tests: media tests skip
	// unless MinIO is reachable, everything else runs without it. The resolver
	// passed to messages falls back to a stub that rejects media references.
	filesSvc, medres := openFilesOrStub(db, metrics)

	// Composed exactly as cmd/api does, including the audit recorder wiring, so
	// that a test which creates a group and then reads the log is exercising the
	// same graph production runs rather than a hand-assembled one.
	auditSvc := audit.New(db, metrics)
	usersSvc.SetAuditor(auditSvc)
	chatsSvc := chats.New(db, usersSvc, presenceSvc)
	chatsSvc.SetAuditor(auditSvc)
	msgSvc := messages.New(db, metrics, medres)
	msgSvc.SetAuditor(auditSvc)
	// The bots link, closed the same way cmd/api closes it. Both directions are
	// needed before any test can observe a command reaching a bot, so a test that
	// found the queue empty would be testing a half-wired graph rather than the
	// dispatch decision.
	botSvc := bots.New(db, rdb, metrics)
	botSvc.SetAuditRecorder(auditSvc)
	botSvc.SetSender(msgSvc)
	msgSvc.SetBotDispatcher(botSvc)
	return &testEnv{
		db:       db,
		rdb:      rdb,
		metrics:  metrics,
		users:    usersSvc,
		presence: presenceSvc,
		files:    filesSvc,
		typing:   typing.New(rdb),
		chats:    chatsSvc,
		messages: msgSvc,
		folders:  folders.New(db),
		audit:    auditSvc,
		bots:     botSvc,
		auth: auth.New(db, rdb, &config.Config{
			AppEnv:          "test",
			JWTSecret:       []byte(testJWTSecret),
			OTPHMACSecret:   []byte(testOTPSecret),
			AccessTokenTTL:  15 * time.Minute,
			RefreshTokenTTL: 24 * time.Hour,
			OTPDevPrint:     false,
		}, metrics, usersSvc),
	}, nil
}

// openFilesOrStub returns a real files service when MinIO is up, otherwise a
// stub resolver so constructing messages never blocks on storage.
//
// The credentials come from BLOOM_S3_*, the same variables the server and the e2e
// suite read, rather than being hardcoded. They used to be minioadmin, which made
// the suite silently only work against a default-credential object store: point
// .env at a real key and every media test failed with "Access Denied", which
// reads like a broken server rather than a test that was asking for the wrong
// password. See the note in .env.example -- the objectstore credentials exist
// twice, as MINIO_ROOT_* for the container and as BLOOM_S3_* for the server, and
// they are meant to hold the same value.
func openFilesOrStub(db *store.DB, metrics *observability.Metrics) (*files.Service, messages.MediaResolver) {
	bucket, err := storage.Open(ctx, config.S3{
		Endpoint:  envOr("BLOOM_S3_ENDPOINT", "localhost:9000"),
		AccessKey: envOr("BLOOM_S3_ACCESS_KEY", "minioadmin"),
		SecretKey: envOr("BLOOM_S3_SECRET_KEY", "minioadmin"),
		Bucket:    "bloom-media",
		Region:    "us-east-1",
	})
	if err == nil {
		return files.New(db, metrics, bucket, 25<<20), files.New(db, metrics, bucket, 25<<20)
	}
	return nil, noopMedia{}
}

type noopMedia struct{}

func (noopMedia) Resolve(context.Context, string, string) (*rpc.File, error) {
	return nil, messages.ErrNotFound
}

// ensureDatabase connects to the parent server and provisions bloom_test.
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

// envOr reads a variable, falling back to the default compose also defaults to,
// so a test and the stack it talks to cannot disagree about a credential.
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// newUser mints a throwaway user with a unique principal.
func (e *testEnv) newUser(t *testing.T) *store.User {
	t.Helper()
	mail := fmt.Sprintf("it_%s@bloom.test", uuid.NewString()[:12])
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

// newGroup creates a group or channel conversation with one owner (role
// 'owner') and any number of plain members (role 'member'), and returns its id.
//
// It goes through the service rather than writing rows directly, so the tests
// that use it exercise the same creation path production does and cannot drift
// from it. The first member id in the list, if any, is left as a plain member;
// elevation is always a separate, separately authorized act.
func (e *testEnv) newGroup(t *testing.T, kind, title, ownerID string, memberIDs ...string) string {
	t.Helper()
	dto, err := e.chats.CreateGroup(ctx, ownerID, chats.CreateGroupReq{
		Kind:      kind,
		Title:     title,
		MemberIDs: memberIDs,
	})
	if err != nil {
		t.Fatalf("newGroup(%s): %v", kind, err)
	}
	return dto.ID
}

// groupWith creates a group owned by owner containing the given members, which
// is the starting point for most group, channel, and slow-mode tests.
func (e *testEnv) groupWith(t *testing.T, ownerID string, memberIDs ...string) *chats.DTO {
	t.Helper()
	dto, err := e.chats.CreateGroup(ctx, ownerID, chats.CreateGroupReq{
		Title:     "Test Group",
		MemberIDs: memberIDs,
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	return dto
}

// messageCount counts a chat's messages, used to assert that a refused or
// rolled-back send left no row behind.
func (e *testEnv) messageCount(t *testing.T, chatID string) int {
	t.Helper()
	var n int
	if err := e.db.Pool.QueryRow(ctx,
		`select count(*) from messages where conversation_id = $1::uuid and deleted_at is null`,
		chatID).Scan(&n); err != nil {
		t.Fatalf("messageCount: %v", err)
	}
	return n
}

// memberCount reads the denormalized conversations.member_count. It is asserted
// directly rather than derived from a member listing because the invariant under
// test is that the stored column is correct, not that a query can count rows.
func (e *testEnv) memberCount(t *testing.T, chatID string) int {
	t.Helper()
	var n int
	if err := e.db.Pool.QueryRow(ctx,
		`select member_count from conversations where id = $1::uuid`, chatID).Scan(&n); err != nil {
		t.Fatalf("memberCount: %v", err)
	}
	return n
}

// setRole changes one member's rank, acting as actorID. It goes through the
// service so the rank guards are in the path; a test that wants to assert a
// guard rejects the call uses setRoleErr instead.
func (e *testEnv) setRole(t *testing.T, chatID, actorID, userID, role string) {
	t.Helper()
	if err := e.chats.SetRole(ctx, actorID, chatID, userID, role); err != nil {
		t.Fatalf("setRole(%s -> %s): %v", userID, role, err)
	}
}

// setRoleErr is setRole for the negative cases, returning the error instead of
// failing the test.
func (e *testEnv) setRoleErr(chatID, actorID, userID, role string) error {
	return e.chats.SetRole(ctx, actorID, chatID, userID, role)
}

// setPerms writes a member's override row through the service, which is the
// only production caller of perms.ParseKeys and therefore the boundary where
// unknown keys are rejected.
func (e *testEnv) setPerms(t *testing.T, chatID, actorID, userID string, grant, revoke []string) {
	t.Helper()
	if err := e.chats.SetMemberPerms(ctx, actorID, chatID, userID, grant, revoke); err != nil {
		t.Fatalf("setPerms: %v", err)
	}
}

// setPermsRaw writes an override row directly, bypassing the service.
//
// It exists for exactly one test: the one asserting that a row naming a
// permission this build does not recognize is ignored by the read path instead
// of widening or collapsing the member's authority. Such a row cannot be
// produced through the service — SetMemberPerms rejects unknown keys — so the
// resilience being tested is specifically about a row from outside the service,
// and using the service here would make the test vacuous.
func (e *testEnv) setPermsRaw(t *testing.T, chatID, userID string, grant, revoke []string) {
	t.Helper()
	if grant == nil {
		grant = []string{}
	}
	if revoke == nil {
		revoke = []string{}
	}
	if _, err := e.db.Pool.Exec(ctx, `
		insert into conversation_member_permissions (conversation_id, user_id, grant_perms, revoke_perms)
		values ($1::uuid, $2::uuid, $3::text[], $4::text[])
		on conflict (conversation_id, user_id)
		do update set grant_perms = $3, revoke_perms = $4, updated_at = now()`,
		chatID, userID, grant, revoke); err != nil {
		t.Fatalf("setPermsRaw: %v", err)
	}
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
		// A build-tagged run exists to exercise the real database, so with no
		// database reachable it has tested nothing. Skipping made `go test
		// -tags integration` exit 0, which is indistinguishable from a green run
		// in CI and in a developer's terminal: the suite silently stops
		// protecting anything the day the infra check fails. Fail loudly instead,
		// and keep skipping only when a caller opts in.
		if os.Getenv("BLOOM_SKIP_WITHOUT_INFRA") == "1" {
			t.Skip("PostgreSQL/Redis unreachable: run docker compose up -d and retry")
		}
		t.Fatalf("PostgreSQL/Redis unreachable: run docker compose up -d and retry " +
			"(set BLOOM_SKIP_WITHOUT_INFRA=1 to skip instead of failing)")
	}
	return globalTestEnv
}
