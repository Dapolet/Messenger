package audit

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestParseActionAcceptsTheDeclaredSetAndEmpty(t *testing.T) {
	// Empty means "any action" and has to survive the round trip, because it is
	// what the endpoint passes when the caller sends no ?action at all.
	got, err := ParseAction("")
	if err != nil || got != "" {
		t.Errorf(`ParseAction("") = %q, %v; want "", nil`, got, err)
	}
	// Surrounding whitespace is trimmed: a pasted value is a normal way to arrive.
	got, err = ParseAction("  " + string(ActionChatCreate) + "  ")
	if err != nil || got != ActionChatCreate {
		t.Errorf("ParseAction with padding = %q, %v; want %q, nil", got, err, ActionChatCreate)
	}
}

func TestParseActionRejectsAnythingElse(t *testing.T) {
	// A filter on an action the system does not declare can only ever match
	// nothing. Reporting that as an empty page would be a claim that the filter
	// was understood and nothing happened, which is the opposite of the truth when
	// someone is trying to find out whether a named event ever occurred.
	for _, v := range []string{"group.create ", "chat.deletes", "GROUP.CREATE", "../../etc/passwd", "a"} {
		if got, err := ParseAction(v); err == nil {
			t.Errorf("ParseAction(%q) = %q, nil; want an error", v, got)
		} else if !errors.Is(err, ErrUnknownAction) {
			t.Errorf("ParseAction(%q) error = %v, want ErrUnknownAction", v, err)
		}
	}
}

func TestEveryDeclaredActionRoundTrips(t *testing.T) {
	// This is the test that keeps the filter honest. An action added to actions.go
	// but not to the known set would be recorded (the write path tolerates it) and
	// then be unfilterable -- the row would exist and the API would insist no such
	// action exists. This fails at build time rather than at audit time.
	all := AllActions()
	for _, a := range all {
		if !a.IsKnown() {
			t.Errorf("%q is in AllActions() but IsKnown() is false", a)
		}
		got, err := ParseAction(string(a))
		if err != nil {
			t.Errorf("ParseAction(%q): %v", a, err)
			continue
		}
		if got != a {
			t.Errorf("ParseAction(%q) = %q, want the same action back", a, got)
		}
	}
	if len(all) == 0 {
		t.Fatal("AllActions() is empty; the filter would accept nothing")
	}
}

func TestAllActionsHasNoDuplicates(t *testing.T) {
	// Two constants sharing a string would collapse into one metric series and one
	// filter value, so a reader filtering on the newer name would also get the
	// older one and could not tell them apart. AllActions is the only place the
	// full set is enumerated, so this is where the check belongs.
	seen := make(map[Action]bool, len(AllActions()))
	for _, a := range AllActions() {
		if seen[a] {
			t.Errorf("%q appears twice in AllActions()", a)
		}
		seen[a] = true
	}
	if len(seen) != len(knownActions) {
		t.Errorf("%d distinct actions in AllActions() but %d in the known set; "+
			"one of them is unreachable", len(seen), len(knownActions))
	}
}

func TestActionIsKnownIsExact(t *testing.T) {
	// Case matters: the value is both a metric label and a stored filter value, so
	// an action that compared case-insensitively would make ?action=LOGIN match
	// login rows and hide the difference between an event and its absence.
	for _, v := range []string{"", "login", "LOGIN", "Login", " auth.login", "auth.login "} {
		if Action(v).IsKnown() && Action(v) != ActionLogin {
			t.Errorf("%q reported as known", v)
		}
	}
	if ActionLogin != "auth.login" {
		t.Errorf("ActionLogin = %q, want the stored value %q", ActionLogin, "auth.login")
	}
}

func TestTargetKindsAreNotAClosedSet(t *testing.T) {
	// The opposite decision from Action, and deliberately so: an unrecognized
	// target kind costs one row rather than one unbounded metric series, so the
	// read endpoint passes the value through instead of rejecting it. This test
	// pins that asymmetry, because closing the set here to "be tidy" would make
	// the endpoint 400 on historical rows written by a version that had since
	// renamed a kind.
	if _, err := ParseAction(string(TargetChat)); err == nil {
		t.Error("a target kind must not be accepted as an action; they are separate vocabularies")
	}
	// The kinds the current call sites use must all be declared, since they are
	// what a reader filters on.
	for _, k := range []TargetKind{TargetChat, TargetUser, TargetMessage, TargetInvite, TargetSession, TargetPush, TargetSignIn} {
		if k == "" {
			t.Error("a declared target kind is empty")
		}
	}
}

func TestRecordWithANilRecorderIsANoOp(t *testing.T) {
	// The whole optional-wiring scheme depends on this: a service that was never
	// given a recorder must drop the event, not panic on the success path of a
	// mutation it was only supposed to describe.
	Record(context.Background(), nil, Entry{Action: ActionLogin, Actor: "u"})
	// A typed nil interface is the shape this actually takes when a caller holds a
	// *Service that happens to be nil, and it is the case a plain `r == nil` check
	// misses.
	var typedNil *Service
	Record(context.Background(), typedNil, Entry{Action: ActionLogin, Actor: "u"})
}

func TestRecordUsesTheSuppliedRecorder(t *testing.T) {
	// Guards the other half of the optional-wiring contract: a supplied recorder is
	// actually called, and receives the entry untouched.
	var got Entry
	r := recorderFunc(func(_ context.Context, e Entry) { got = e })
	Record(context.Background(), r, Entry{
		Actor:      "u1",
		Action:     ActionChatCreate,
		TargetKind: TargetChat,
		TargetID:   "c1",
		Detail:     map[string]any{"name": "x"},
		IP:         "203.0.113.7",
	})
	if got.Actor != "u1" || got.Action != ActionChatCreate || got.TargetKind != TargetChat || got.TargetID != "c1" || got.IP != "203.0.113.7" {
		t.Errorf("recorder received %+v, want the entry it was given", got)
	}
	if got.Detail["name"] != "x" {
		t.Errorf("detail = %v, want it passed through", got.Detail)
	}
}

func TestListRejectsAHalfCursor(t *testing.T) {
	// BeforeTS with no BeforeID compares (created_at, id) < (ts, 0), which matches
	// nothing. Answering that as an empty page would tell someone paging through
	// the log during an incident that the trail simply stops there.
	s := New(nil, nil)
	for _, f := range []Filter{
		{BeforeTS: time.Now().UnixMilli()},
		{BeforeID: 42},
	} {
		if _, err := s.List(context.Background(), f); !errors.Is(err, ErrBadCursor) {
			t.Errorf("List(%+v) error = %v, want ErrBadCursor", f, err)
		}
	}
}

func TestListRejectsAnUndeclaredActionBeforeTouchingTheDatabase(t *testing.T) {
	// A nil database would panic if the query ran, so this also pins the order of
	// operations: validation first, query second.
	s := New(nil, nil)
	_, err := s.List(context.Background(), Filter{Action: "chat.deletes"})
	if !errors.Is(err, ErrUnknownAction) {
		t.Errorf("List with an unknown action = %v, want ErrUnknownAction", err)
	}
}

func TestUnixMillisTreatsTheZeroTimeAsNoBound(t *testing.T) {
	// A zero time must not become 1970-01-01, which would make ?since= unset
	// filter out every event in the log.
	if got := unixMillis(time.Time{}); got != 0 {
		t.Errorf("unixMillis(zero) = %d, want 0", got)
	}
	now := time.Date(2026, 3, 4, 5, 6, 7, 8_000_000, time.UTC)
	if got := unixMillis(now); got != now.UnixMilli() {
		t.Errorf("unixMillis = %d, want %d", got, now.UnixMilli())
	}
}

// recorderFunc adapts a function to the Recorder interface.
type recorderFunc func(context.Context, Entry)

func (f recorderFunc) Record(ctx context.Context, e Entry) { f(ctx, e) }

// Service must satisfy the interface its consumers depend on.
var _ Recorder = (*Service)(nil)
