// Package ratelimit implements sliding-window rate limiting on Redis.
// Buckets are keyed by a caller-provided identifier (IP, destination, uid...).
package ratelimit

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Limiter counts events per window with 1-second granularity using a sorted
// set of event timestamps (sliding window, ~O(members) cost per check which is
// fine for the per-request small windows we use).
type Limiter struct {
	rdb  *redis.Client
	key  string
	ttl  time.Duration
	max  int
	win  time.Duration
}

// New creates a limiter whose key is <prefix>:<bucket>. max events are allowed
// per window win. Keys expire shortly after the window so unused buckets don't
// accumulate.
func New(rdb *redis.Client, prefix string, max int, win time.Duration) *Limiter {
	return &Limiter{rdb: rdb, key: prefix, ttl: 2 * win, max: max, win: win}
}

// Allow reports whether bucket.id may proceed and records the attempt.
func (l *Limiter) Allow(ctx context.Context, bucket string) (bool, int, error) {
	return l.allow(ctx, bucket, false)
}

// AllowBlocking consumes a slot even on failure (for counting attempts).
func (l *Limiter) Record(ctx context.Context, bucket string) error {
	_, _, err := l.allow(ctx, bucket, true)
	return err
}

func (l *Limiter) allow(ctx context.Context, bucket string, countFailure bool) (bool, int, error) {
	key := fmt.Sprintf("%s:%s", l.key, bucket)
	now := float64(time.Now().UnixMilli()) / 1000
	cutoff := now - l.win.Seconds()

	// Trim stale entries, count fresh ones, then add the new event if allowed.
	pipe := l.rdb.TxPipeline()
	pipe.ZRemRangeByScore(ctx, key, "0", fmt.Sprintf("%f", cutoff))
	pipe.ZCard(ctx, key)
	pipe.Expire(ctx, key, l.ttl)
	cmds, err := pipe.Exec(ctx)
	if err != nil {
		return false, 0, err
	}
	count := cmds[1].(*redis.IntCmd).Val()

	if count >= int64(l.max) {
		return false, int(count), nil
	}
	if err := l.rdb.ZAdd(ctx, key, redis.Z{Score: now, Member: fmt.Sprintf("%d", time.Now().UnixNano())}).Err(); err != nil {
		return false, int(count), err
	}
	if _, err := l.rdb.Expire(ctx, key, l.ttl).Result(); err != nil {
		return false, int(count), err
	}
	return true, int(count) + 1, nil
}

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