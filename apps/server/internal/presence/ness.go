// Package presence tracks online/offline state in Redis with per-node
// connection counters so state stays correct across multiple gateway nodes.
package presence

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	onlineTTL  = 75 * time.Second
	offlineTTL = 24 * time.Hour
	connKeyTTL = 1 * time.Hour
)

// State is the persisted representation of one user's presence.
type State struct {
	Online     bool  `json:"online"`
	LastSeenAt int64 `json:"last_seen_at"` // unix millis
}

func connKey(uid string) string  { return "presence:conns:" + uid }
func stateKey(uid string) string { return "presence:" + uid }

type Service struct {
	rdb *redis.Client
}

func New(rdb *redis.Client) *Service { return &Service{rdb: rdb} }

// Connect registers a new socket for a user; returns true when this is the
// user's first connection across all nodes (i.e. a presence transition).
func (s *Service) Connect(ctx context.Context, uid string) (bool, error) {
	n, err := s.rdb.Incr(ctx, connKey(uid)).Result()
	if err != nil {
		return false, err
	}
	_ = s.rdb.Expire(ctx, connKey(uid), connKeyTTL).Err()
	if n == 1 {
		if err := s.setOnline(ctx, uid); err != nil {
			return true, err
		}
		return true, nil
	}
	return false, nil
}

// Touch refreshes the online lease; called from connection heartbeats.
func (s *Service) Touch(ctx context.Context, uid string) error {
	return s.setOnline(ctx, uid)
}

// Disconnect removes a socket; returns true when the user is now offline.
func (s *Service) Disconnect(ctx context.Context, uid string, lastSeenMs int64) (bool, error) {
	n, err := s.rdb.Decr(ctx, connKey(uid)).Result()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return false, nil
	}
	_ = s.rdb.Del(ctx, connKey(uid)).Err()
	st, _ := json.Marshal(State{Online: false, LastSeenAt: lastSeenMs})
	if err := s.rdb.Set(ctx, stateKey(uid), st, offlineTTL).Err(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) setOnline(ctx context.Context, uid string) error {
	st, _ := json.Marshal(State{Online: true, LastSeenAt: time.Now().UnixMilli()})
	return s.rdb.Set(ctx, stateKey(uid), st, onlineTTL).Err()
}

// Get returns the known state for a user (online=false/last seen 0 when never
// seen, but callers must respect the user's own privacy settings).
func (s *Service) Get(ctx context.Context, uid string) (State, error) {
	raw, err := s.rdb.Get(ctx, stateKey(uid)).Bytes()
	if err == redis.Nil {
		return State{}, nil
	}
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return State{}, err
	}
	return st, nil
}

// Key is exported for channel naming.
func Key(uid string) string { return fmt.Sprintf("presence:%s", uid) }
