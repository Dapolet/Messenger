//go:build integration

package integration

import (
	"sync"
	"testing"

	"github.com/google/uuid"
)

// TestSeqAllocatorAndIdempotency drives the transactional per-chat sequence
// allocator plus the client_message_id idempotency claim end to end.
func TestSeqAllocatorAndIdempotency(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	clientID := uuid.NewString()
	first, created, err := env.messages.Send(ctx, a.ID, textReq(chatID, clientID, "hi"))
	if err != nil {
		t.Fatalf("first send: %v", err)
	}
	if !created {
		t.Fatal("first send reported not-created")
	}
	if first.Seq != 1 {
		t.Fatalf("first seq = %d, want 1", first.Seq)
	}

	// The same client_message_id must replay the identical message without
	// consuming a new sequence slot or re-broadcasting.
	replay, created, err := env.messages.Send(ctx, a.ID, textReq(chatID, clientID, "hi"))
	if err != nil {
		t.Fatalf("replay send: %v", err)
	}
	if created {
		t.Fatal("replay reported created=true")
	}
	if replay.Id != first.Id || replay.Seq != first.Seq {
		t.Fatalf("replay diverged: id %s seq %d vs original id %s seq %d",
			replay.Id, replay.Seq, first.Id, first.Seq)
	}

	watermark, err := env.db.ConversationLastSeq(ctx, chatID)
	if err != nil {
		t.Fatalf("ConversationLastSeq: %v", err)
	}
	if watermark != 1 {
		t.Fatalf("watermark after idempotent replay = %d, want 1", watermark)
	}
}

// TestConcurrentSendsAllocateUniqueSeq asserts 20 parallel sends each get a
// distinct, in-order sequence number with no gaps.
func TestConcurrentSendsAllocateUniqueSeq(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	const n = 20
	var wg sync.WaitGroup
	seqs := make(chan int64, n)
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "c"))
			if err != nil {
				errs <- err
				return
			}
			seqs <- int64(m.Seq)
		}()
	}
	wg.Wait()
	close(errs)
	close(seqs)
	for err := range errs {
		t.Fatalf("concurrent send: %v", err)
	}

	seen := make(map[int64]bool)
	var max int64
	for s := range seqs {
		if seen[s] {
			t.Fatalf("duplicate seq %d allocated", s)
		}
		seen[s] = true
		if s > max {
			max = s
		}
	}
	if len(seen) != n {
		t.Fatalf("allocated %d seqs, want %d", len(seen), n)
	}
	// Allocate from the reserved conversation start: seqs 1..n exactly.
	if max != n {
		t.Fatalf("max seq = %d, want %d", max, n)
	}
}

// TestConcurrentDuplicateSendSettles asserts racing retries of the same
// client_message_id yield one winner and one identical replayed message.
func TestConcurrentDuplicateSendSettles(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	clientID := uuid.NewString()
	var wg sync.WaitGroup
	results := make(chan *struct {
		id      string
		seq     int64
		created bool
	}, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, created, err := env.messages.Send(ctx, a.ID, textReq(chatID, clientID, "dup"))
			if err != nil {
				t.Errorf("duplicate send: %v", err)
				return
			}
			results <- &struct {
				id      string
				seq     int64
				created bool
			}{m.Id, int64(m.Seq), created}
		}()
	}
	wg.Wait()
	close(results)

	createdCount := 0
	var wantID string
	var wantSeq int64
	for r := range results {
		if r.created {
			createdCount++
		}
		if wantID == "" {
			wantID, wantSeq = r.id, r.seq
		}
		if r.id != wantID {
			t.Fatalf("duplicate senders converged to different messages")
		}
		if r.seq != wantSeq {
			t.Fatalf("duplicate senders converged to different seqs: %d vs %d", r.seq, wantSeq)
		}
	}
	if createdCount != 1 {
		t.Fatalf("created count = %d, want exactly 1", createdCount)
	}
	if wantSeq == 0 || wantID == "" {
		t.Fatal("duplicate resend returned empty identity")
	}
}

// TestGetOrCreateDirectRace asserts parallel get-or-create converges on a
// single conversation.
func TestGetOrCreateDirectRace(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)

	var wg sync.WaitGroup
	chatIDs := make(chan struct {
		id      string
		created bool
	}, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			chat, created, err := env.db.GetOrCreateDirect(ctx, a.ID, b.ID)
			if err != nil {
				t.Errorf("GetOrCreateDirect: %v", err)
				return
			}
			chatIDs <- struct {
				id      string
				created bool
			}{chat.ID, created}
		}()
	}
	wg.Wait()
	close(chatIDs)

	var createdCount int
	var want string
	for r := range chatIDs {
		if r.created {
			createdCount++
		}
		if want == "" {
			want = r.id
		}
		if r.id != want {
			t.Fatalf("races converged on different conversations")
		}
	}
	if createdCount != 1 {
		t.Fatalf("created counts = %d, want exactly 1", createdCount)
	}
}
