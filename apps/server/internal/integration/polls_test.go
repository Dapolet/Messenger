//go:build integration

package integration

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
)

// sendPoll creates a poll message with two options and returns the stored msg.
func sendPoll(t *testing.T, env *testEnv, chatID, userID, question string, anonymous bool, opts ...string) *rpc.Message {
	t.Helper()
	poll := &rpc.Poll{Question: question, Anonymous: anonymous}
	for i, o := range opts {
		poll.Options = append(poll.Options, &rpc.PollOption{Text: o, Id: uint32(i + 1)})
	}
	req := &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: uuid.NewString(),
		Content: &rpc.MessageContent{
			Type: &rpc.MessageContent_Poll{Poll: &rpc.PollContent{Poll: poll}},
		},
	}
	msg, created, err := env.messages.Send(ctx, userID, req)
	if err != nil || !created {
		t.Fatalf("Send poll: err=%v created=%v", err, created)
	}
	if msg.Kind != rpc.MessageKind_MESSAGE_KIND_POLL {
		t.Fatalf("poll kind = %v, want POLL", msg.Kind)
	}
	return msg
}

// optionCounts flattens a poll snapshot into option_id -> (votes,mine).
func optionCounts(p *rpc.Poll) map[uint32]struct {
	votes int
	mine  bool
} {
	out := map[uint32]struct {
		votes int
		mine  bool
	}{}
	for _, o := range p.GetOptions() {
		out[o.GetId()] = struct {
			votes int
			mine  bool
		}{int(o.GetVotes()), o.GetMine()}
	}
	return out
}

func TestPollVoteMoveRemoveAndPerObserverMine(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg := sendPoll(t, env, chatID, a.ID, "lunch?", false, "pizza", "sushi")

	// A votes option 1: count 1, mine for A, total 1.
	poll, err := env.messages.Vote(ctx, a.ID, chatID, msg.Id, 1, false)
	if err != nil {
		t.Fatalf("Vote(a): %v", err)
	}
	if c := optionCounts(poll); !(c[1].votes == 1 && c[1].mine && c[2].votes == 0 && !c[2].mine) {
		t.Fatalf("after A vote = %+v", c)
	}
	if poll.GetTotalVotes() != 1 {
		t.Fatalf("total after A vote = %d, want 1", poll.GetTotalVotes())
	}

	// B votes option 1: count 2, mine only for B, still not for A when read
	// through B's observer lens.
	poll, err = env.messages.Vote(ctx, b.ID, chatID, msg.Id, 1, false)
	if err != nil {
		t.Fatalf("Vote(b): %v", err)
	}
	if c := optionCounts(poll); !(c[1].votes == 2 && c[1].mine) {
		t.Fatalf("B observer sees %+v", c)
	}

	// A moves to option 2: option 1 drops to 1, option 2 is mine for A.
	poll, err = env.messages.Vote(ctx, a.ID, chatID, msg.Id, 2, false)
	if err != nil {
		t.Fatalf("Vote(a move): %v", err)
	}
	c := optionCounts(poll)
	if !(c[1].votes == 1 && c[2].votes == 1 && c[2].mine) {
		t.Fatalf("after A move = %+v", c)
	}
	if poll.GetTotalVotes() != 2 {
		t.Fatalf("total after move = %d, want 2", poll.GetTotalVotes())
	}

	// A withdraws entirely.
	poll, err = env.messages.Vote(ctx, a.ID, chatID, msg.Id, 0, true)
	if err != nil {
		t.Fatalf("Vote(a remove): %v", err)
	}
	c = optionCounts(poll)
	if !(c[1].votes == 1 && c[2].votes == 0 && !c[1].mine && !c[2].mine) {
		t.Fatalf("after remove = %+v", c)
	}
	if poll.GetTotalVotes() != 1 {
		t.Fatalf("total after remove = %d, want 1", poll.GetTotalVotes())
	}

	// List hydrates per-observer mine for the requesting user.
	rows, _, err := env.messages.List(ctx, chatID, int64(msg.Seq)+1, 10, b.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(rows) == 0 {
		t.Fatalf("List returned no rows")
	}
	var listed *rpc.Message
	for _, m := range rows {
		if m.Id == msg.Id {
			listed = m
		}
	}
	if listed == nil {
		t.Fatalf("poll not in list")
	}
	c = optionCounts(listed.GetContent().GetPoll().GetPoll())
	if !(c[1].votes == 1 && c[1].mine) {
		t.Fatalf("B list hydration = %+v, want option 1 votes=1 mine", c)
	}
}

func TestPollValidationAndClose(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg := sendPoll(t, env, chatID, a.ID, "who wins?", false, "team A", "team B")

	// Invalid option id is rejected.
	if _, err := env.messages.Vote(ctx, b.ID, chatID, msg.Id, 99, false); !errors.Is(err, messages.ErrInvalid) {
		t.Fatalf("invalid option: err = %v, want ErrInvalid", err)
	}
	// Voting on a non-poll message is rejected.
	textMsg, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "plain"))
	if err != nil {
		t.Fatalf("send text: %v", err)
	}
	if _, err := env.messages.Vote(ctx, a.ID, chatID, textMsg.Id, 1, false); !errors.Is(err, messages.ErrInvalid) {
		t.Fatalf("vote on text: err = %v, want ErrInvalid", err)
	}

	// Only the creator may close.
	if _, err := env.messages.ClosePollMessage(ctx, b.ID, chatID, msg.Id); !errors.Is(err, messages.ErrNotOwned) {
		t.Fatalf("close by non-creator: err = %v, want ErrNotOwned", err)
	}

	// Close by creator freezes the poll.
	poll, err := env.messages.ClosePollMessage(ctx, a.ID, chatID, msg.Id)
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	if !poll.GetClosed() {
		t.Fatalf("closed poll reports open")
	}

	// Votes (set and remove) are rejected after close.
	if _, err := env.messages.Vote(ctx, b.ID, chatID, msg.Id, 1, false); !errors.Is(err, messages.ErrInvalid) {
		t.Fatalf("vote after close: err = %v, want ErrInvalid", err)
	}
	if _, err := env.messages.Vote(ctx, b.ID, chatID, msg.Id, 0, true); !errors.Is(err, messages.ErrInvalid) {
		t.Fatalf("remove after close: err = %v, want ErrInvalid", err)
	}

	// The stored content carries closed=true through the read path.
	rows, _, err := env.messages.List(ctx, chatID, int64(msg.Seq)+1, 10, b.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, m := range rows {
		if m.Id == msg.Id && !m.GetContent().GetPoll().GetPoll().GetClosed() {
			t.Fatalf("read path reports open poll after close")
		}
	}
}

func TestPollAnonymousNeverSetsMine(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg := sendPoll(t, env, chatID, a.ID, "secret ballot?", true, "one", "two")

	poll, err := env.messages.Vote(ctx, b.ID, chatID, msg.Id, 1, false)
	if err != nil {
		t.Fatalf("Vote(b): %v", err)
	}
	if !poll.GetAnonymous() {
		t.Fatalf("anonymous flag lost")
	}
	for _, o := range poll.GetOptions() {
		if o.GetMine() {
			t.Fatalf("anonymous poll carries mine: %+v", o)
		}
	}
	if poll.GetTotalVotes() != 1 {
		t.Fatalf("total for anonymous = %d, want 1", poll.GetTotalVotes())
	}
}

// TestPollStoreSemantics drives the store layer directly (bypassing the
// messages service): the one-vote-per-user primary key, vote moves, withdraw,
// the bulk totals projection with per-observer mine, the empty-batch fast
// path, and ClosePoll's kind guard.
func TestPollStoreSemantics(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	c := env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg := sendPoll(t, env, chatID, a.ID, "lunch?", false, "pizza", "sushi")
	msg2 := sendPoll(t, env, chatID, a.ID, "drinks?", false, "tea", "coffee")

	// Distinct voters on the same option: totals count unique users.
	if err := env.db.UpsertPollVote(ctx, chatID, msg.Id, a.ID, 1); err != nil {
		t.Fatalf("upsert a: %v", err)
	}
	if err := env.db.UpsertPollVote(ctx, chatID, msg.Id, b.ID, 1); err != nil {
		t.Fatalf("upsert b: %v", err)
	}

	// Bulk projection: two keys returned, per-observer mine from the observer.
	got, err := env.db.PollVotesForMessages(ctx, chatID, []string{msg.Id, msg2.Id}, a.ID)
	if err != nil {
		t.Fatalf("PollVotesForMessages: %v", err)
	}
	if v := got[msg.Id]; v == nil || !(v.ByOption[1] == 2 && v.Total == 2 && v.Mine == 1) {
		t.Fatalf("msg totals = %+v, want opt1=2 total=2 mine=1", v)
	}
	if v := got[msg2.Id]; v != nil && (len(v.ByOption) != 0 || v.Mine != 0) {
		t.Fatalf("msg2 should have no votes, got %+v", v)
	}

	// A moves to option 2: the PK moves the row, so option 1 loses a voter.
	if err := env.db.UpsertPollVote(ctx, chatID, msg.Id, a.ID, 2); err != nil {
		t.Fatalf("upsert a move: %v", err)
	}
	got, err = env.db.PollVotesForMessages(ctx, chatID, []string{msg.Id}, a.ID)
	if err != nil {
		t.Fatalf("PollVotesForMessages (move): %v", err)
	}
	v := got[msg.Id]
	if !(v.ByOption[1] == 1 && v.ByOption[2] == 1 && v.Total == 2 && v.Mine == 2) {
		t.Fatalf("after move = %+v, want 1/1 total 2 mine 2", v)
	}

	// A third user who never voted sees the same totals without a mine.
	got, err = env.db.PollVotesForMessages(ctx, chatID, []string{msg.Id}, c.ID)
	if err != nil {
		t.Fatalf("PollVotesForMessages (observer c): %v", err)
	}
	if v = got[msg.Id]; v.Mine != 0 || v.Total != 2 {
		t.Fatalf("non-voter view = %+v, want no mine total 2", v)
	}

	// Withdraw removes the vote entirely.
	if err := env.db.ClearPollVote(ctx, chatID, msg.Id, b.ID); err != nil {
		t.Fatalf("clear b: %v", err)
	}
	got, err = env.db.PollVotesForMessages(ctx, chatID, []string{msg.Id}, a.ID)
	if err != nil {
		t.Fatalf("PollVotesForMessages (clear): %v", err)
	}
	if v = got[msg.Id]; !(v.ByOption[1] == 0 && v.ByOption[2] == 1 && v.Total == 1) {
		t.Fatalf("after clear = %+v, want option2=1 total 1", v)
	}

	// Unknown and empty message-id batches are safe no-op paths.
	ok, err := env.db.PollVotesForMessages(ctx, chatID, nil, a.ID)
	if err != nil || len(ok) != 0 {
		t.Fatalf("nil batch = %v err=%v, want empty map", ok, err)
	}
	ok, err = env.db.PollVotesForMessages(ctx, chatID, []string{uuid.NewString()}, a.ID)
	if err != nil {
		t.Fatalf("unknown batch: %v", err)
	}
	if _, exists := ok[msg.Id]; exists {
		t.Fatalf("unknown batch leaked msg totals")
	}

	// ClosePoll is idempotent for poll rows (the service rejects a second
	// close before this layer; the store just restamps closed=true) but is
	// guarded by kind: text and unknown messages report no rows.
	if err := env.db.ClosePoll(ctx, chatID, msg.Id); err != nil {
		t.Fatalf("close poll: %v", err)
	}
	if err := env.db.ClosePoll(ctx, chatID, msg.Id); err != nil {
		t.Fatalf("second close = %v, want idempotent no-op", err)
	}
	if err := env.db.ClosePoll(ctx, chatID, msg2.Id); err != nil {
		t.Fatalf("close second poll: %v", err)
	}
	textMsg, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "plain"))
	if err != nil {
		t.Fatalf("send text: %v", err)
	}
	if err := env.db.ClosePoll(ctx, chatID, textMsg.Id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("close text = %v, want ErrNoRows", err)
	}
	if err := env.db.ClosePoll(ctx, chatID, uuid.NewString()); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("close unknown = %v, want ErrNoRows", err)
	}
}
