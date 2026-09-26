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

// OnlineSet resolves the online flag for a batch of users in a single Redis
// round trip, reporting only the users that are currently online.
//
// Callers that would otherwise issue one Get per user use this. Push fan-out
// across a large group's membership is the motivating case: a per-user GET
// made the cost of one notification proportional to the group's member count,
// and those round trips dominated the actual delivery work.
//
// Users that are absent, offline, or whose stored state is unreadable are
// omitted from the result. An error is returned only when the whole lookup
// fails, so a caller can tell "nobody is online" apart from "we could not tell".
func (s *Service) OnlineSet(ctx context.Context, uids []string) (map[string]struct{}, error) {
	out := make(map[string]struct{}, len(uids))
	if len(uids) == 0 {
		return out, nil
	}
	// MGet returns values positionally, so the key and id slices are built
	// together and walked by the same index. Duplicates are collapsed up front
	// so a user with several devices does not cost several slots.
	keys := make([]string, 0, len(uids))
	ids := make([]string, 0, len(uids))
	seen := make(map[string]struct{}, len(uids))
	for _, uid := range uids {
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}
		keys = append(keys, stateKey(uid))
		ids = append(ids, uid)
	}
	vals, err := s.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	for i, raw := range vals {
		payload, ok := raw.(string)
		if !ok {
			continue
		}
		var st State
		if err := json.Unmarshal([]byte(payload), &st); err != nil || !st.Online {
			continue
		}
		out[ids[i]] = struct{}{}
	}
	return out, nil
}
