//go:build integration

package integration

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/messages"
	"morse/server/internal/rpc"
)

// findReaction returns the summary for emoji on msg, or nil.
func findReaction(msg *rpc.Message, emoji string) *rpc.Reaction {
	for _, r := range msg.GetReactions() {
		if r.GetEmoji() == emoji {
			return r
		}
	}
	return nil
}

// summarize flattens a message's reactions into emoji->(count,mine).
func summarize(msg *rpc.Message) map[string]struct {
	count int
	mine  bool
} {
	out := map[string]struct {
		count int
		mine  bool
	}{}
	for _, r := range msg.GetReactions() {
		out[r.GetEmoji()] = struct {
			count int
			mine  bool
		}{int(r.GetCount()), r.GetMine()}
	}
	return out
}

func TestReactReplaceRemoveAndPerObserverMine(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg, created, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "who's in"))
	if err != nil || !created {
		t.Fatalf("Send: err=%v created=%v", err, created)
	}

	// A reacts thumbs-up: count 1, mine for A.
	updated, err := env.messages.React(ctx, a.ID, chatID, msg.Id, "👍", false)
	if err != nil {
		t.Fatalf("React(a): %v", err)
	}
	if r := summarize(updated); !(r["👍"].count == 1 && r["👍"].mine) {
		t.Fatalf("after A react = %+v, want [👍:1 mine]", r)
	}

	// B reacts the same: count 2, mine for both observers.
	updated, err = env.messages.React(ctx, b.ID, chatID, msg.Id, "👍", false)
	if err != nil {
		t.Fatalf("React(b): %v", err)
	}
	for label, obs := range map[string]string{"a": a.ID, "b": b.ID} {
		got, err := env.messages.React(ctx, obs, chatID, msg.Id, "👍", false)
		if err != nil {
			t.Fatalf("React(%s existing): %v", label, err)
		}
		if r := summarize(got); !(r["👍"].count == 2 && r["👍"].mine) {
			t.Fatalf("observer %s sees %+v, want [👍:2 mine]", label, r)
		}
	}

	// B switches to heart: replaces B's thumbs-up.
	updated, err = env.messages.React(ctx, b.ID, chatID, msg.Id, "❤️", false)
	if err != nil {
		t.Fatalf("React(b heart): %v", err)
	}
	if !(summarize(updated)["👍"].count == 1 && summarize(updated)["❤️"].count == 1) {
		t.Fatalf("after switch = %+v, want [👍:1 ❤️:1]", summarize(updated))
	}

	// Per-observer mine: A holds thumbs-up, B holds heart.
	gotA, err := env.messages.React(ctx, a.ID, chatID, msg.Id, "👍", false)
	if err != nil {
		t.Fatalf("React(a peek): %v", err)
	}
	rA := summarize(gotA)
	if !(rA["👍"].count == 1 && rA["👍"].mine && !rA["❤️"].mine) {
		t.Fatalf("A sees %+v, want mine on 👍 only", rA)
	}
	gotB, err := env.messages.React(ctx, b.ID, chatID, msg.Id, "❤️", false)
	if err != nil {
		t.Fatalf("React(b peek): %v", err)
	}
	rB := summarize(gotB)
	if !(rB["❤️"].count == 1 && rB["❤️"].mine && !rB["👍"].mine) {
		t.Fatalf("B sees %+v, want mine on ❤️ only", rB)
	}

	// A removes: only B's heart remains; A's observer view drops mine.
	remaining, err := env.messages.React(ctx, a.ID, chatID, msg.Id, "", true)
	if err != nil {
		t.Fatalf("React(a remove): %v", err)
	}
	rR := summarize(remaining)
	if len(rR) != 1 || !(rR["❤️"].count == 1 && !rR["❤️"].mine) {
		t.Fatalf("after A remove = %+v, want [❤️:1 mine=false]", rR)
	}

	// Full removal empties summaries.
	empty, err := env.messages.React(ctx, b.ID, chatID, msg.Id, "❤️", true)
	if err != nil {
		t.Fatalf("React(b remove): %v", err)
	}
	if len(summarize(empty)) != 0 {
		t.Fatalf("after both remove = %+v, want none", summarize(empty))
	}

	// List hydrates reactions per-observer on page fetch.
	if _, err := env.messages.React(ctx, a.ID, chatID, msg.Id, "👍", false); err != nil {
		t.Fatalf("React(re-add): %v", err)
	}
	list, _, err := env.messages.List(ctx, chatID, 999, 100, b.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var listed *rpc.Message
	for _, m := range list {
		if m.Id == msg.Id {
			listed = m
			break
		}
	}
	if listed == nil {
		t.Fatalf("List missing sent message")
	}
	rl := summarize(listed)
	if !(rl["👍"].count == 1 && !rl["👍"].mine) {
		t.Fatalf("B's List view = %+v, want [👍:1 mine=false]", rl)
	}
	listA, _, err := env.messages.List(ctx, chatID, 999, 100, a.ID)
	if err != nil {
		t.Fatalf("List(a): %v", err)
	}
	for _, m := range listA {
		if m.Id == msg.Id {
			if r := summarize(m); !(r["👍"].mine) {
				t.Fatalf("A's List view = %+v, want mine on 👍", r)
			}
		}
	}
}

func TestReactValidationAndNotFound(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	msg, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "validated"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}

	cases := []struct {
		name   string
		user   string
		chat   string
		msgID  string
		emoji  string
		remove bool
		want   error
	}{
		{"empty emoji", b.ID, chatID, msg.Id, "", false, messages.ErrInvalid},
		{"emoji too long", b.ID, chatID, msg.Id, "😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀", false, messages.ErrInvalid},
		{"malformed message id", b.ID, chatID, "not-a-uuid", "👍", false, messages.ErrInvalid},
		{"unknown message", b.ID, chatID, uuid.NewString(), "👍", false, messages.ErrNotFound},
		{"unknown chat", b.ID, uuid.NewString(), msg.Id, "👍", false, messages.ErrNotFound},
	}
	for _, tc := range cases {
		if _, err := env.messages.React(ctx, tc.user, tc.chat, tc.msgID, tc.emoji, tc.remove); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	// Reacting to a "deleted for everyone" tombstone is rejected.
	deleted, err := env.messages.DeleteForEveryone(ctx, a.ID, chatID, msg.Id)
	if err != nil {
		t.Fatalf("DeleteForEveryone: %v", err)
	}
	_ = deleted
	if _, err := env.messages.React(ctx, b.ID, chatID, msg.Id, "👍", false); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("react on deleted = %v, want ErrNotFound", err)
	}
}

// TestReactEdgeReplaceSameEmoji only resolves to an identical summary.
func TestReactEdgeReplaceSameEmoji(t *testing.T) {
	env := infra(t)
	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	msg, _, err := env.messages.Send(ctx, a.ID, textReq(chatID, uuid.NewString(), "dupe"))
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	for i := 0; i < 3; i++ {
		got, err := env.messages.React(ctx, b.ID, chatID, msg.Id, "🔥", false)
		if err != nil {
			t.Fatalf("React repeat %d: %v", i, err)
		}
		if findReaction(got, "🔥") == nil || int(findReaction(got, "🔥").GetCount()) != 1 {
			t.Fatalf("repeat %d: %+v, want [🔥:1]", i, summarize(got))
		}
	}
}
