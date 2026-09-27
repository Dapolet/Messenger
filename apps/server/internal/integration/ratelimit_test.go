//go:build integration

package integration

// Sliding-window rate limiting against the real Redis.
//
// The limiter's whole contract is arithmetic over a sorted set of timestamps, and
// the arithmetic is only visible end to end: a fixed-window implementation passes
// every "N requests then denied" test and still lets 2N through across a window
// boundary. So the tests below are about the window *sliding* -- that a denied
// request does not extend the block, and that old events fall out on their own.

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"bloom/server/internal/ratelimit"
)

// limiter builds a limiter with a prefix unique to the test, so leftovers from a
// previous run cannot make a test pass or fail spuriously. The prefix is returned
// because the key layout ("<prefix>:<bucket>") is unexported, and the tests that
// inspect the raw sorted set need to reconstruct it.
func (e *testEnv) limiter(t *testing.T, max int, win time.Duration) (*ratelimit.Limiter, string) {
	t.Helper()
	prefix := "rl:test:" + uuid.NewString()[:8]
	return ratelimit.New(e.rdb, prefix, max, win), prefix
}

func bucketKey(prefix, bucket string) string { return prefix + ":" + bucket }

func (e *testEnv) mustAllow(t *testing.T, l *ratelimit.Limiter, bucket string) (bool, int) {
	t.Helper()
	ok, n, err := l.Allow(ctx, bucket)
	if err != nil {
		t.Fatalf("Allow(%s): %v", bucket, err)
	}
	return ok, n
}

// TestLimiterAllowsExactlyMaxThenDenies: the boundary. An off-by-one here is the
// difference between a user who can retry and a user locked out.
func TestLimiterAllowsExactlyMaxThenDenies(t *testing.T) {
	env := infra(t)
	l, _ := env.limiter(t, 3, time.Minute)
	bucket := "b1"

	for i := 1; i <= 3; i++ {
		if ok, n := env.mustAllow(t, l, bucket); !ok {
			t.Fatalf("request %d of 3 denied, want allowed", i)
		} else if n != i {
			t.Fatalf("request %d reported count %d, want %d", i, n, i)
		}
	}
	if ok, _ := env.mustAllow(t, l, bucket); ok {
		t.Fatal("4th request in the window allowed, want denied")
	}
}

// TestLimiterStaysDeniedWithinTheWindow: once tripped it must stay tripped, or a
// brute-force attempt gets a fresh budget on every retry.
func TestLimiterStaysDeniedWithinTheWindow(t *testing.T) {
	env := infra(t)
	l, _ := env.limiter(t, 1, time.Minute)
	bucket := "b1"

	if ok, _ := env.mustAllow(t, l, bucket); !ok {
		t.Fatal("first request denied")
	}
	for i := 0; i < 5; i++ {
		if ok, _ := env.mustAllow(t, l, bucket); ok {
			t.Fatalf("request %d after the limit was allowed", i+2)
		}
	}
}

// TestLimiterDenialDoesNotExtendTheWindow is the sliding-window property, and the
// reason this is not a fixed window. A denied request is not recorded, so the
// block lifts as soon as the *allowed* events age out -- rather than restarting
// the clock on every rejected attempt, which is what turns a limiter into a
// lockout an attacker can extend indefinitely.
func TestLimiterDenialDoesNotExtendTheWindow(t *testing.T) {
	env := infra(t)
	// A 2s window with a 1s budget, driven with a short clock so the test is not
	// dominated by a sleep it does not need to assert on.
	l, _ := env.limiter(t, 1, 2*time.Second)
	bucket := "b1"

	if ok, _ := env.mustAllow(t, l, bucket); !ok {
		t.Fatal("first request denied")
	}
	if ok, _ := env.mustAllow(t, l, bucket); ok {
		t.Fatal("second request allowed within the window")
	}

	// Hammer the limiter while it is blocked. If these attempts were recorded the
	// window would keep moving forward and the user would stay locked out.
	deadline := time.Now().Add(1500 * time.Millisecond)
	denials := 0
	for time.Now().Before(deadline) {
		if ok, _ := env.mustAllow(t, l, bucket); !ok {
			denials++
		}
		time.Sleep(50 * time.Millisecond)
	}
	if denials == 0 {
		t.Fatal("expected the limiter to be denying during the window")
	}

	// The original allowed event is now older than the window, so the next request
	// is admitted -- despite the denied attempts in between.
	time.Sleep(700 * time.Millisecond)
	if ok, _ := env.mustAllow(t, l, bucket); !ok {
		t.Fatal("limiter still blocking after the window elapsed; denials extended it")
	}
}

// TestLimiterBucketsAreIndependent: two users from the same IP must not share a
// budget, or one of them locks out the other.
func TestLimiterBucketsAreIndependent(t *testing.T) {
	env := infra(t)
	l, _ := env.limiter(t, 1, time.Minute)

	if ok, _ := env.mustAllow(t, l, "user-a"); !ok {
		t.Fatal("user-a's first request denied")
	}
	if ok, _ := env.mustAllow(t, l, "user-b"); !ok {
		t.Fatal("user-b denied because user-a used the budget")
	}
	if ok, _ := env.mustAllow(t, l, "user-a"); ok {
		t.Fatal("user-a allowed a second request")
	}
}

// TestLimiterDeniedRequestReturnsTheCount: the caller surfaces this in
// Retry-After, so it has to be the count at the time of refusal, not zero.
func TestLimiterDeniedRequestReturnsTheCount(t *testing.T) {
	env := infra(t)
	l, _ := env.limiter(t, 2, time.Minute)
	bucket := "b1"

	env.mustAllow(t, l, bucket)
	env.mustAllow(t, l, bucket)
	ok, n := env.mustAllow(t, l, bucket)

	if ok {
		t.Fatal("third request allowed, want denied")
	}
	if n != 2 {
		t.Fatalf("denied request reported count %d, want 2", n)
	}
}

// TestLimiterKeyOutlivesTheWindow pins the 2x TTL. One window's worth of slack is
// what lets a request just past the boundary still be counted, rather than
// arriving at an empty bucket.
func TestLimiterKeyOutlivesTheWindow(t *testing.T) {
	env := infra(t)
	win := 30 * time.Second
	l, prefix := env.limiter(t, 5, win)
	bucket := "b1"

	env.mustAllow(t, l, bucket)

	got, err := env.rdb.TTL(ctx, bucketKey(prefix, bucket)).Result()
	if err != nil {
		t.Fatalf("TTL(%s): %v", bucketKey(prefix, bucket), err)
	}
	// New sets ttl = 2*win. Less than the window itself would drop the bucket
	// before it could expire the events in it.
	if got <= win || got > 2*win+5*time.Second {
		t.Fatalf("bucket TTL = %v, want between %v and %v", got, win, 2*win)
	}
}

func TestLimiterResetClearsEveryBucket(t *testing.T) {
	env := infra(t)
	l, _ := env.limiter(t, 1, time.Minute)

	env.mustAllow(t, l, "a")
	env.mustAllow(t, l, "b")
	if ok, _ := env.mustAllow(t, l, "a"); ok {
		t.Fatal("bucket a should be exhausted")
	}

	if err := l.Reset(ctx); err != nil {
		t.Fatalf("Reset: %v", err)
	}

	// Both buckets must be usable again, not just one -- a partial Reset is worse
	// than none, because it looks like it worked.
	if ok, _ := env.mustAllow(t, l, "a"); !ok {
		t.Fatal("bucket a still blocked after Reset")
	}
	if ok, _ := env.mustAllow(t, l, "b"); !ok {
		t.Fatal("bucket b still blocked after Reset")
	}
}

// TestRecordCountsARejectedAttempt pins the fixed behaviour.
//
// Record's doc says it "consumes a slot even on failure (for counting attempts)",
// and it takes a countFailure parameter for exactly that. The parameter used to
// be accepted and then never read, so allow() added the event only on the
// success path and Record was byte-for-byte the same operation as Allow.
//
// The consequence was that a limiter configured to count *attempts* counted only
// successes: a caller relying on Record to stop credential stuffing would have
// let through unlimited failed attempts -- the failure case being the one that
// matters. No call site uses Record today, so nothing was misbehaving; it was a
// trap for the first caller.
func TestRecordCountsARejectedAttempt(t *testing.T) {
	env := infra(t)
	l, prefix := env.limiter(t, 2, time.Minute)
	bucket := "b1"

	// Two "attempts" recorded.
	if err := l.Record(ctx, bucket); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := l.Record(ctx, bucket); err != nil {
		t.Fatalf("Record: %v", err)
	}

	// The bucket is full, so the third attempt is refused by Allow -- and the
	// bucket must still hold only the two successes at this point.
	if ok, n := env.mustAllow(t, l, bucket); ok {
		t.Fatal("third request allowed, want denied")
	} else if n != 2 {
		t.Fatalf("count reported by the refusal = %d, want 2", n)
	}

	// A third Record is the refused attempt. Because the point of Record is to
	// count attempts, it must still consume a slot rather than being dropped.
	if err := l.Record(ctx, bucket); err != nil {
		t.Fatalf("Record (over the ceiling): %v", err)
	}

	// Assert the shape of the sorted set directly so the intent is unambiguous:
	// the refusal is on the record, which is the whole difference between Record
	// and Allow.
	n2, err := env.rdb.ZCard(ctx, bucketKey(prefix, bucket)).Result()
	if err != nil {
		t.Fatalf("ZCard: %v", err)
	}
	if n2 != 3 {
		t.Fatalf("bucket holds %d events, want 3: the refused attempt is recorded", n2)
	}

	// And it keeps counting past the ceiling, which is what stops a caller from
	// reporting an unbounded run of failed attempts.
	if err := l.Record(ctx, bucket); err != nil {
		t.Fatalf("Record: %v", err)
	}
	n3, err := env.rdb.ZCard(ctx, bucketKey(prefix, bucket)).Result()
	if err != nil {
		t.Fatalf("ZCard: %v", err)
	}
	if n3 != 4 {
		t.Fatalf("bucket holds %d events, want 4: attempts keep counting", n3)
	}
}

// TestAllowDoesNotExtendTheWindowOnARefusal guards the other half of the split.
//
// Once the distinction exists, the two entry points have to differ deliberately:
// Allow is for throughput, so a refused request must not be added, or a client
// held in a penalty box would keep pushing the bucket's recovery out and never
// regain access.
func TestAllowDoesNotExtendTheWindowOnARefusal(t *testing.T) {
	env := infra(t)
	l, prefix := env.limiter(t, 2, time.Minute)
	bucket := "b1"

	if ok, _ := env.mustAllow(t, l, bucket); !ok {
		t.Fatal("first request denied")
	}
	if ok, _ := env.mustAllow(t, l, bucket); !ok {
		t.Fatal("second request denied")
	}
	if ok, _ := env.mustAllow(t, l, bucket); ok {
		t.Fatal("third request allowed, want denied")
	}

	n, err := env.rdb.ZCard(ctx, bucketKey(prefix, bucket)).Result()
	if err != nil {
		t.Fatalf("ZCard: %v", err)
	}
	if n != 2 {
		t.Fatalf("bucket holds %d events, want 2: Allow records successes only", n)
	}
}

// TestRecordAndAllowAgree pins the same point from the other side: the two methods
// are not two behaviours, they are one.
func TestRecordAndAllowAgree(t *testing.T) {
	env := infra(t)
	recorder, _ := env.limiter(t, 5, time.Minute)
	allower, _ := env.limiter(t, 5, time.Minute)
	bucket := "b1"

	for i := 0; i < 5; i++ {
		if err := recorder.Record(ctx, bucket); err != nil {
			t.Fatalf("Record: %v", err)
		}
		env.mustAllow(t, allower, bucket)
	}
	recOK, _ := env.mustAllow(t, recorder, bucket)
	allowOK, _ := env.mustAllow(t, allower, bucket)

	if recOK != allowOK {
		t.Fatalf("Record-based bucket allowed=%v but Allow-based allowed=%v; they should match", recOK, allowOK)
	}
}
