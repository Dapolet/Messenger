package sync

import (
	"context"
	"errors"
	"testing"

	"morse/server/internal/store"
)

func lookup(seqs map[string]int64) lastSeqFunc {
	return func(_ context.Context, chatID string) (int64, error) {
		if s, ok := seqs[chatID]; ok {
			return s, nil
		}
		return 0, store.ErrNotFound
	}
}

func TestGapsFor(t *testing.T) {
	const (
		a    = "chat-a"
		b    = "chat-b"
		c    = "chat-c" // in cursors but not a member
		dead = "chat-dead"
	)
	membership := map[string]struct{}{a: {}, b: {}, dead: {}}
	seqs := map[string]int64{a: 10, b: 4, dead: 7}

	cases := []struct {
		name    string
		cursors map[string]uint64
		want    []string
	}{
		{
			name:    "behind cursor yields gap",
			cursors: map[string]uint64{a: 7},
			want:    []string{a},
		},
		{
			name:    "cursor at watermark yields no gap",
			cursors: map[string]uint64{b: 4},
			want:    nil,
		},
		{
			name:    "observer ahead of watermark yields no gap",
			cursors: map[string]uint64{a: 12},
			want:    nil,
		},
		{
			name:    "non-member chat is ignored",
			cursors: map[string]uint64{c: 0},
			want:    nil,
		},
		{
			name: "multiple gaps are sorted by chat id",
			cursors: map[string]uint64{
				b: 1,
				a: 9,
			},
			want: []string{a, b},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gaps, err := gapsFor(context.Background(), membership, tc.cursors, lookup(seqs))
			if err != nil {
				t.Fatalf("gapsFor: %v", err)
			}
			if len(gaps) != len(tc.want) {
				t.Fatalf("gapsFor = %+v, want %d entries", gaps, len(tc.want))
			}
			for i, g := range gaps {
				if g.ConversationId != tc.want[i] {
					t.Errorf("gaps[%d].ConversationId = %q, want %q", i, g.ConversationId, tc.want[i])
				}
			}
		})
	}
}

func TestGapsForErrorPropagation(t *testing.T) {
	boom := errors.New("boom")
	_, err := gapsFor(context.Background(),
		map[string]struct{}{"x": {}},
		map[string]uint64{"x": 1},
		func(context.Context, string) (int64, error) { return 0, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("gapsFor(err) = %v, want boom", err)
	}
}
