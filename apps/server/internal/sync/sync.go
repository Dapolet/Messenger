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

// Gaps computes SyncGap entries for a client. Only chats the user is actually
// a member of (and that it reported a cursor for) are considered, so offline
// membership changes cannot leak into cursors before the client learns of them.
func (d *Detector) Gaps(ctx context.Context, membership map[string]struct{}, cursors map[string]uint64) ([]*rpc.SyncGap, error) {
	chatIDs := make([]string, 0, len(cursors))
	for chatID := range cursors {
		if _, ok := membership[chatID]; ok {
			chatIDs = append(chatIDs, chatID)
		}
	}
	sort.Strings(chatIDs)

	gaps := make([]*rpc.SyncGap, 0)
	for _, chatID := range chatIDs {
		lastSeq, err := d.db.ConversationLastSeq(ctx, chatID)
		if err != nil {
			if err == store.ErrNotFound {
				continue
			}
			return nil, err
		}
		cursor := cursors[chatID]
		if int64(cursor) < lastSeq {
			gaps = append(gaps, &rpc.SyncGap{
				ConversationId: chatID,
				AfterSeq:       cursor,
			})
		}
	}
	return gaps, nil
}