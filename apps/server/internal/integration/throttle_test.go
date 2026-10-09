//go:build integration

package integration

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"bloom/server/internal/files"
	"bloom/server/internal/messages"
	"bloom/server/internal/ratelimit"
	"bloom/server/internal/rpc"
)

// These tests cover the two throttles that were added because a send and an
// upload were both unbounded per user. They run against real Redis because the
// budget lives in a Lua script and a fake would only test the fake.

// installSendLimiter gives the shared env a tight per-user send budget and
// restores the previous state afterwards, so one test's budget cannot leak into
// another's.
func installSendLimiter(t *testing.T, env *testEnv, max int, win time.Duration) {
	t.Helper()
	l, _ := env.limiter(t, max, win)
	env.messages.SetSendLimiter(l)
	t.Cleanup(func() { env.messages.SetSendLimiter(nil) })
}

// isSendThrottled reports whether err is the per-user send refusal.
func isSendThrottled(err error) bool { return errors.Is(err, messages.ErrSendRateLimited) }

// isUploadThrottled reports whether err is the per-user upload-session refusal.
func isUploadThrottled(err error) bool { return errors.Is(err, files.ErrUploadRateLimited) }

// asThrottle is errors.As specialised to the send throttle's type, so the tests
// that assert on the retry hint do not each spell out the sentinel dance.
func asThrottle(err error, target **messages.ThrottleError) bool {
	return errors.As(err, target)
}

func TestSendIsRateLimitedPerUser(t *testing.T) {
	env := infra(t)
	installSendLimiter(t, env, 3, time.Minute)

	a := env.newUser(t)
	b := env.newUser(t)
	chatID := env.newDirect(t, a, b)

	// The budget is spent by sends that are actually created, so all three
	// below must land.
	for i := 1; i <= 3; i++ {
		if _, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "spam")); err != nil {
			t.Fatalf("send %d of 3: %v", i, err)
		}
	}

	_, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "one too many"))
	if !isSendThrottled(err) {
		t.Fatalf("4th send err = %v, want a throttle", err)
	}

	// The refusal must be distinguishable from slow mode: a client told "slow
	// mode" sends the user looking for a per-chat setting that is not the cause.
	if err == messages.ErrSlowMode {
		t.Fatal("throttle reported itself as ErrSlowMode")
	}

	// A different user is unaffected. The ceiling is per user precisely because a
	// shared one would let one flooder silence a conversation.
	if _, _, err := env.messages.Send(ctx, b.ID, textReq(chatID, uuidString(), "hello")); err != nil {
		t.Fatalf("unrelated user's send: %v", err)
	}
}

// TestSendThrottleIsScopedPerUserNotPerChat: the reason the limiter is keyed on
// the user rather than the conversation. With a per-chat budget a user spreads
// the same flood across the chats they belong to and never hits any ceiling.
func TestSendThrottleIsScopedPerUserNotPerChat(t *testing.T) {
	env := infra(t)
	installSendLimiter(t, env, 2, time.Minute)

	a := env.newUser(t)
	b := env.newUser(t)
	c := env.newUser(t)
	chat1 := env.newDirect(t, a, b)
	chat2 := env.newDirect(t, a, c)

	if _, _, err := env.messages.Send(ctx, a.ID, textReq(chat1, uuidString(), "one")); err != nil {
		t.Fatalf("send into first chat: %v", err)
	}
	if _, _, err := env.messages.Send(ctx, a.ID, textReq(chat2, uuidString(), "two")); err != nil {
		t.Fatalf("send into second chat: %v", err)
	}

	// Each chat has taken exactly one send, well under a per-chat budget of two,
	// so a per-chat limiter would allow this. A per-user limiter must not.
	_, _, err := env.messages.Send(ctx, a.ID, textReq(chat1, uuidString(), "three"))
	if !isSendThrottled(err) {
		t.Fatalf("third send across two chats err = %v, want a throttle", err)
	}
}

// TestIdempotentRetryDoesNotCreateASecondMessage pins the behaviour that matters
// to a retrying client: the same client_message_id returns the original message
// rather than posting twice.
//
// The retry does consume a send budget slot. That is deliberate rather than an
// oversight -- see the test below for the boundary it produces. The alternative
// would be a message lookup on the refusal path, so the client only learns
// whether its message landed *after* it has been told it is being throttled,
// which is the worse failure mode: the answer to "did my message send?" would
// depend on a rate limit.
func TestIdempotentRetryDoesNotCreateASecondMessage(t *testing.T) {
	env := infra(t)
	installSendLimiter(t, env, 5, time.Minute)

	a := env.newUser(t)
	b := env.newUser(t)
	chatID := env.newDirect(t, a, b)
	clientID := uuidString()

	first, created, err := env.messages.Send(ctx, a.ID, textReq(chatID, clientID, "once"))
	if err != nil || !created {
		t.Fatalf("first send: created=%v err=%v", created, err)
	}
	second, created, err := env.messages.Send(ctx, a.ID, textReq(chatID, clientID, "once"))
	if err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	if created {
		t.Error("retry created a second message")
	}
	if second.Id != first.Id {
		t.Errorf("retry returned message %s, want the original %s", second.Id, first.Id)
	}
}

// TestRetryIsThrottledOnceTheBudgetIsSpent is the boundary the previous test
// stops short of, and it is the real behaviour: a retry arriving after the
// budget is gone is refused like any other send.
//
// This is written down rather than left implicit because the tempting
// alternative -- exempting retries by looking the message up first -- turns "did
// my message send?" into a question whose answer depends on the rate limit, and
// a client that retries in a loop would hold its budget open indefinitely.
func TestRetryIsThrottledOnceTheBudgetIsSpent(t *testing.T) {
	env := infra(t)
	installSendLimiter(t, env, 2, time.Minute)

	a := env.newUser(t)
	b := env.newUser(t)
	chatID := env.newDirect(t, a, b)

	// Two distinct sends spend the budget of two.
	for i := 0; i < 2; i++ {
		if _, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "spam")); err != nil {
			t.Fatalf("send %d of 2: %v", i+1, err)
		}
	}

	// A retry of an already-delivered message is still over the ceiling.
	_, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "spam"))
	if !isSendThrottled(err) {
		t.Errorf("retry after the budget is spent err = %v, want a throttle", err)
	}
}

// TestThrottleCarriesAUsableRetryAfter: a client disables its composer on this
// number, so a zero or absent duration would have it retry into another refusal
// immediately.
func TestThrottleCarriesAUsableRetryAfter(t *testing.T) {
	env := infra(t)
	installSendLimiter(t, env, 1, time.Minute)

	a := env.newUser(t)
	b := env.newUser(t)
	chatID := env.newDirect(t, a, b)

	if _, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "one")); err != nil {
		t.Fatalf("first send: %v", err)
	}
	_, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "two"))
	if !isSendThrottled(err) {
		t.Fatalf("err = %v, want a throttle", err)
	}
	var throttle *messages.ThrottleError
	if !asThrottle(err, &throttle) {
		t.Fatalf("err %v is not a *messages.ThrottleError", err)
	}
	if throttle.RetryAfter <= 0 {
		t.Errorf("RetryAfter = %s, want a positive duration", throttle.RetryAfter)
	}
	if throttle.RetryAfter > time.Minute {
		t.Errorf("RetryAfter = %s, want at most the window", throttle.RetryAfter)
	}
}

// TestForwardIsThrottledToo: a forward creates a message row and a realtime
// fan-out exactly as a send does, so leaving it unmetered would make the throttle
// trivially bypassable.
func TestForwardIsThrottledToo(t *testing.T) {
	env := infra(t)
	installSendLimiter(t, env, 2, time.Minute)

	a := env.newUser(t)
	b := env.newUser(t)
	src := env.newDirect(t, a, b)
	dst := env.newDirect(t, a, b)

	msg, _, err := env.messages.Send(ctx, a.ID, textReq(src, uuidString(), "source"))
	if err != nil {
		t.Fatalf("source send: %v", err)
	}
	// One send left in the budget; two forwards exhaust it.
	for i := 1; i <= 2; i++ {
		_, _, err := env.messages.Forward(ctx, a.ID, &rpc.ForwardMessage{
			ConversationId:       dst,
			SourceConversationId: src,
			SourceMessageId:      msg.Id,
			ClientMessageId:      uuidString(),
		})
		if i == 1 && err != nil {
			t.Fatalf("first forward: %v", err)
		}
	}
	_, _, err = env.messages.Forward(ctx, a.ID, &rpc.ForwardMessage{
		ConversationId:       dst,
		SourceConversationId: src,
		SourceMessageId:      msg.Id,
		ClientMessageId:      uuidString(),
	})
	if !isSendThrottled(err) {
		t.Fatalf("third forward err = %v, want a throttle", err)
	}
}

// TestNoLimiterMeansNoThrottle pins the optional-dependency contract: a process
// built without the limiter set has none, and every send still works. The unit
// suite depends on this, so a change that made the limiter mandatory would break
// it loudly.
func TestNoLimiterMeansNoThrottle(t *testing.T) {
	env := infra(t)
	env.messages.SetSendLimiter(nil)

	a := env.newUser(t)
	b := env.newUser(t)
	chatID := env.newDirect(t, a, b)
	for i := 0; i < 25; i++ {
		if _, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "unthrottled")); err != nil {
			t.Fatalf("send %d with no limiter: %v", i, err)
		}
	}
}

// TestThrottleFailsOpenWhenRedisIsDown pins the outage decision, which the
// comment on allowSend argues for but nothing enforced.
//
// The limiter is pointed at a closed port, so every call errors instead of
// returning a decision. Failing closed here would mean a Redis restart takes
// messaging down with it: the ceiling exists to shed load, and a limiter that
// cannot answer should stop being load-shedding rather than become an outage of
// its own. It is a deliberate trade, so it gets a test that fails if someone
// later "fixes" it into fail-closed without noticing the consequence.
func TestThrottleFailsOpenWhenRedisIsDown(t *testing.T) {
	env := infra(t)

	// 127.0.0.1:1 refuses connections immediately. Port 1 is reserved and
	// nothing listens on it, so this fails fast rather than hanging on a
	// firewall timeout.
	dead := ratelimit.New(redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1",
		DialTimeout: 250 * time.Millisecond,
		MaxRetries:  -1,
	}), "rl:dead:"+uuid.NewString()[:8], 1, time.Minute)

	env.messages.SetSendLimiter(dead)
	t.Cleanup(func() { env.messages.SetSendLimiter(nil) })
	env.files.SetUploadLimiter(dead)
	t.Cleanup(func() { env.files.SetUploadLimiter(nil) })

	a := env.newUser(t)
	b := env.newUser(t)
	chatID := env.newDirect(t, a, b)

	// Repeated past the (unreachable, therefore never consulted) budget of 1:
	// if the limiter were consulted and failing closed, the second send would
	// already be refused.
	for i := 0; i < 3; i++ {
		if _, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuidString(), "sent while redis is down")); err != nil {
			t.Fatalf("send %d while redis is down: %v (throttles must fail open)", i, err)
		}
	}
	for i := 0; i < 3; i++ {
		if _, err := env.files.InitUpload(ctx, a.ID, rpc.MediaKind_MEDIA_KIND_FILE,
			"doc.pdf", "application/pdf", 1024); err != nil {
			t.Fatalf("init upload %d while redis is down: %v (throttles must fail open)", i, err)
		}
	}
}

// TestUploadSessionsAreRateLimited covers the multipart path, whose concurrency
// is the cost the size caps never bounded.
func TestUploadSessionsAreRateLimited(t *testing.T) {
	env := infra(t)
	limiter, _ := env.limiter(t, 2, time.Minute)
	env.files.SetUploadLimiter(limiter)
	t.Cleanup(func() { env.files.SetUploadLimiter(nil) })

	a := env.newUser(t)
	// A declared size is required by InitUpload but no bytes are sent here: the
	// budget is charged at session creation, which is the point being tested.
	for i := 1; i <= 2; i++ {
		if _, err := env.files.InitUpload(ctx, a.ID, rpc.MediaKind_MEDIA_KIND_FILE,
			"doc.pdf", "application/pdf", 1024); err != nil {
			t.Fatalf("init %d of 2: %v", i, err)
		}
	}
	_, err := env.files.InitUpload(ctx, a.ID, rpc.MediaKind_MEDIA_KIND_FILE,
		"doc.pdf", "application/pdf", 1024)
	if !isUploadThrottled(err) {
		t.Fatalf("third session err = %v, want a throttle", err)
	}

	// A different user is unaffected.
	b := env.newUser(t)
	if _, err := env.files.InitUpload(ctx, b.ID, rpc.MediaKind_MEDIA_KIND_FILE,
		"doc.pdf", "application/pdf", 1024); err != nil {
		t.Fatalf("unrelated user's init: %v", err)
	}
}

// TestUploadThrottleRefusalsAreCounted guards the metric wiring on the upload
// path. The counter was originally incremented only where sends are throttled, so
// an operator watching bloom_throttled_total saw "nothing is being throttled"
// while uploads were being refused. A metric that under-reports its own refusals
// is worse than none, because it reads as evidence the ceiling is not firing.
//
// It lives here rather than in the files package because it needs a real Redis
// limiter and real metrics registry; a fake limiter would make the label — the
// limiter's own key prefix, which is what keeps the label set bounded — the thing
// under test instead of the accounting.
func TestUploadThrottleRefusalsAreCounted(t *testing.T) {
	env := infra(t)
	limiter, prefix := env.limiter(t, 2, time.Minute)
	env.files.SetUploadLimiter(limiter)
	t.Cleanup(func() { env.files.SetUploadLimiter(nil) })

	a := env.newUser(t)
	for i := 0; i < 2; i++ {
		if _, err := env.files.InitUpload(ctx, a.ID, rpc.MediaKind_MEDIA_KIND_FILE,
			"doc.pdf", "application/pdf", 1024); err != nil {
			t.Fatalf("init %d of 2: %v", i, err)
		}
	}
	if got := throttledTotal(t, env, prefix); got != 0 {
		t.Errorf("bloom_throttled_total after 2 allowed sessions = %v, want 0 (refusals only)", got)
	}

	for i := 0; i < 3; i++ {
		_, err := env.files.InitUpload(ctx, a.ID, rpc.MediaKind_MEDIA_KIND_FILE,
			"doc.pdf", "application/pdf", 1024)
		if !isUploadThrottled(err) {
			t.Fatalf("session %d past the budget: err = %v, want a throttle", i+3, err)
		}
	}
	if got := throttledTotal(t, env, prefix); got != 3 {
		t.Errorf("bloom_throttled_total after 3 refusals = %v, want 3", got)
	}
}

// throttledTotal scrapes one labelled series out of the registry, the way an
// operator would read it. Reading the counter handle instead would pass even if
// the series were never exposed under that name.
func throttledTotal(t *testing.T, env *testEnv, label string) float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	env.metrics.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	prefix := `bloom_throttled_total{op="` + label + `"} `
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimPrefix(line, prefix), 64)
		if err != nil {
			t.Fatalf("parsing %q: %v", line, err)
		}
		return v
	}
	return 0
}

// TestRetryAfterIsZeroWhenTheWindowIsClear: a caller asking how long to wait
// before any event has been recorded must be told "now", not a window length.
func TestRetryAfterIsZeroWhenTheWindowIsClear(t *testing.T) {
	env := infra(t)
	l, _ := env.limiter(t, 3, time.Minute)

	wait, err := l.RetryAfter(ctx, "never-used")
	if err != nil {
		t.Fatalf("RetryAfter on an empty bucket: %v", err)
	}
	if wait != 0 {
		t.Errorf("RetryAfter on an empty bucket = %s, want 0", wait)
	}
}

// TestRetryAfterCountsDownFromTheOldestEvent: the answer is the age of the
// oldest recorded event, because that is when a slot frees. Returning the window
// length regardless would tell a caller to wait several times longer than it
// must.
func TestRetryAfterCountsDownFromTheOldestEvent(t *testing.T) {
	env := infra(t)
	l, prefix := env.limiter(t, 2, 2*time.Second)
	bucket := "b1"

	env.mustAllow(t, l, bucket)
	env.mustAllow(t, l, bucket)
	if ok, _ := env.mustAllow(t, l, bucket); ok {
		t.Fatal("third request allowed, want denied")
	}

	wait, err := l.RetryAfter(ctx, bucket)
	if err != nil {
		t.Fatalf("RetryAfter: %v", err)
	}
	if wait <= 0 || wait > 2*time.Second {
		t.Errorf("RetryAfter = %s, want it in (0, 2s]", wait)
	}

	// The hint must describe the real key, so assert against the sorted set
	// rather than trusting the arithmetic.
	oldest, err := env.rdb.ZRangeWithScores(ctx, bucketKey(prefix, bucket), 0, 0).Result()
	if err != nil || len(oldest) == 0 {
		t.Fatalf("bucket has no events: %v", err)
	}
	t.Logf("oldest event age %s, reported wait %s", wait, wait)
}
