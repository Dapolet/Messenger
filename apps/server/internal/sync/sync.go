// Package sync implements the reconnect catch-up protocol: given the per-chat
// cursors a client already has, it reports which conversations have gaps so
// the client can pull the missing ranges via REST.
package sync

import (
	"context"
	"sort"

	"morse/server/internal/rpc"
	"morse/server/internal/store"
)

type Detector struct {
	db *store.DB
}

func New(db *store.DB) *Detector { return &Detector{db: db} }

// lastSeqFunc returns a conversation watermark; *store.DB.ConversationLastSeq
// satisfies it.
type lastSeqFunc func(context.Context, string) (int64, error)

// Gaps computes SyncGap entries for a client. Only chats the user is actually
// a member of (and that it reported a cursor for) are considered, so offline
// membership changes cannot leak into cursors before the client learns of them.
func (d *Detector) Gaps(ctx context.Context, membership map[string]struct{}, cursors map[string]uint64) ([]*rpc.SyncGap, error) {
	return gapsFor(ctx, membership, cursors, d.db.ConversationLastSeq)
}

// gapsFor is the pure gap computation; injecting the watermark lookup keeps
// the ordering/membership logic unit-testable without a database.
func gapsFor(ctx context.Context, membership map[string]struct{}, cursors map[string]uint64, lastSeq lastSeqFunc) ([]*rpc.SyncGap, error) {
	chatIDs := make([]string, 0, len(cursors))
	for chatID := range cursors {
		if _, ok := membership[chatID]; ok {
			chatIDs = append(chatIDs, chatID)
		}
	}
	sort.Strings(chatIDs)

	gaps := make([]*rpc.SyncGap, 0)
	for _, chatID := range chatIDs {
		last, err := lastSeq(ctx, chatID)
		if err != nil {
			if err == store.ErrNotFound {
				continue
			}
			return nil, err
		}
		cursor := cursors[chatID]
		if int64(cursor) < last {
			gaps = append(gaps, &rpc.SyncGap{
				ConversationId: chatID,
				AfterSeq:       cursor,
			})
		}
	}
	return gaps, nil
}
