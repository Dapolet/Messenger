// Package ratelimit implements sliding-window rate limiting on Redis.
// Buckets are keyed by a caller-provided identifier (IP, destination, uid...).
package ratelimit

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Limiter counts events per window using a sorted set of event timestamps
// (sliding window, ~O(members) cost per check which is fine for the small
// windows we use). The trim/count/add sequence runs as one Redis Lua script so
// concurrent requests cannot both observe a boundary and overshoot the budget:
// the previous pipeline-then-ZAdd version was a check-then-act race that an
// attacker with many open sockets (or parallel OTP guesses) could split open.
type Limiter struct {
	rdb *redis.Client
	key string
	ttl time.Duration
	max int
	win time.Duration
}

// allowScript does the whole decision in one atomic script:
//
//  1. drop events older than the window (ZREMRANGEBYSCORE),
//  2. count what is left (ZCARD),
//  3. if the budget allows (or the caller counts attempts) record the event and
//     refresh the key TTL.
//
// Returning the final count and decision from the script, rather than
// recomputing them after the fact, is what makes the window authoritative even
// when a burst of requests land in the same millisecond.
var allowScript = redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local cutoff = tonumber(ARGV[2])
local max = tonumber(ARGV[3])
local ttl = tonumber(ARGV[4])
local member = ARGV[5]
local count_failure = ARGV[6] == "1"

redis.call("ZREMRANGEBYSCORE", key, 0, cutoff)
local count = redis.call("ZCARD", key)
local allowed = count < max
if allowed or count_failure then
  redis.call("ZADD", key, now, member)
  redis.call("EXPIRE", key, ttl)
  return {count + 1, 1}
end
return {count, 0}
`)

// New creates a limiter whose key is <prefix>:<bucket>. max events are allowed
// per window win. Keys expire shortly after the window so unused buckets don't
// accumulate.
func New(rdb *redis.Client, prefix string, max int, win time.Duration) *Limiter {
	return &Limiter{rdb: rdb, key: prefix, ttl: 2 * win, max: max, win: win}
}

// RetryAfter reports how long a caller that has just been refused should wait
// before retrying: the time until the oldest recorded event falls out of the
// window, which is the earliest moment a slot can free up.
//
// It is a lower bound rather than a promise. The window is sliding, so a caller
// that keeps retrying sees the bound hold steady instead of shrinking, and a
// caller sharing the bucket with others can wait longer. Returning it lets a
// client show a real countdown and set Retry-After, which beats having it
// guess a fixed delay and immediately fail again.
//
// The limiter must have been constructed with max >= 1; a zero max means every
// call is refused and there is no event to measure a wait from.
func (l *Limiter) RetryAfter(ctx context.Context, bucket string) (time.Duration, error) {
	key := fmt.Sprintf("%s:%s", l.key, bucket)
	// The oldest surviving event is the one whose expiry frees a slot, so the
	// answer is that event's age, not the window length. A missing key means the
	// window is already clear, so there is nothing to wait for.
	oldest, err := l.rdb.ZRangeWithScores(ctx, key, 0, 0).Result()
	if err != nil {
		return 0, err
	}
	if len(oldest) == 0 {
		return 0, nil
	}
	score := oldest[0].Score
	wait := l.win - time.Duration((float64(time.Now().UnixMilli())/1000-score)*float64(time.Second))
	if wait < 0 {
		return 0, nil
	}
	return wait, nil
}

// Allow reports whether bucket.id may proceed and records the attempt.
func (l *Limiter) Allow(ctx context.Context, bucket string) (bool, int, error) {
	return l.allow(ctx, bucket, false)
}

// Record counts an attempt unconditionally, including one that is refused. It is
// the operation a limiter needs when the interesting event is the *failure*:
// counting only the successes would let unlimited rejected attempts through, so
// callers that want attempts rather than throughput use this.
func (l *Limiter) Record(ctx context.Context, bucket string) error {
	_, _, err := l.allow(ctx, bucket, true)
	return err
}

func (l *Limiter) allow(ctx context.Context, bucket string, countFailure bool) (bool, int, error) {
	key := fmt.Sprintf("%s:%s", l.key, bucket)
	now := float64(time.Now().UnixMilli()) / 1000
	cutoff := now - l.win.Seconds()
	member := fmt.Sprintf("%d", time.Now().UnixNano())
	cf := "0"
	if countFailure {
		cf = "1"
	}

	res, err := allowScript.Run(ctx, l.rdb, []string{key},
		fmt.Sprintf("%f", now),
		fmt.Sprintf("%f", cutoff),
		fmt.Sprintf("%d", l.max),
		fmt.Sprintf("%d", int64(l.ttl.Seconds())),
		member, cf,
	).Result()
	if err != nil {
		return false, 0, err
	}
	arr, ok := res.([]any)
	if !ok || len(arr) != 2 {
		return false, 0, fmt.Errorf("ratelimit: unexpected script result %T", res)
	}
	count, ok := arr[0].(int64)
	if !ok {
		return false, 0, fmt.Errorf("ratelimit: unexpected count %T", arr[0])
	}
	allowed, ok := arr[1].(int64)
	if !ok {
		return false, 0, fmt.Errorf("ratelimit: unexpected decision %T", arr[1])
	}
	return allowed == 1, int(count), nil
}

// Name is the limiter's prefix, suitable as a bounded metric label. It is the
// key namespace rather than a user- or route-supplied string, so labelling a
// counter with it cannot grow the label set without bound.
func (l *Limiter) Name() string { return l.key }

// Reset clears all buckets with this prefix (used by tests).
func (l *Limiter) Reset(ctx context.Context) error {
	iter := l.rdb.Scan(ctx, 0, l.key+":*", 100).Iterator()
	for iter.Next(ctx) {
		if err := l.rdb.Del(ctx, iter.Val()).Err(); err != nil {
			return err
		}
	}
	return iter.Err()
}
