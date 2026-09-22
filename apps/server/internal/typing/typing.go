// Package typing stores transient "is typing" flags in Redis. Flags are
// ephemeral by design: they expire after a few seconds and are never written
// to the database.
package typing

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

const flagTTL = 5 * time.Second

type Service struct {
	rdb *redis.Client
}

func New(rdb *redis.Client) *Service { return &Service{rdb: rdb} }

func flagKey(chatID, userID string) string {
	return fmt.Sprintf("typing:%s:%s", chatID, userID)
}

func (s *Service) Set(ctx context.Context, chatID, userID string) error {
	return s.rdb.Set(ctx, flagKey(chatID, userID), "1", flagTTL).Err()
}

func (s *Service) Clear(ctx context.Context, chatID, userID string) error {
	return s.rdb.Del(ctx, flagKey(chatID, userID)).Err()
}

func (s *Service) ClearAll(ctx context.Context, chatID string) error {
	iter := s.rdb.Scan(ctx, 0, fmt.Sprintf("typing:%s:*", chatID), 100).Iterator()
	for iter.Next(ctx) {
		if err := s.rdb.Del(ctx, iter.Val()).Err(); err != nil {
			return err
		}
	}
	return iter.Err()
}
