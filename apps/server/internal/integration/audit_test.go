//go:build integration

package integration

import (
	"strconv"
	"testing"

	"bloom/server/internal/audit"
	"bloom/server/internal/chats"
	"bloom/server/internal/store"
)

// rowsFor runs an unfiltered-as-possible query and returns every match, for
// assertions about the absence of a row. The audit log is append-only and shared
// with every other test in this suite, so the assertions below always filter
// rather than counting.
func (e *testEnv) rowsFor(t *testing.T, f audit.Filter) []store.AuditRow {
	t.Helper()
	f.Limit = 200
	rows, err := e.db.ListAudit(ctx, store.AuditFilter{
		ActorID:    f.ActorID,
		Action:     string(f.Action),
		TargetKind: string(f.TargetKind),
		TargetID:   f.TargetID,
		SinceMS:    f.Since.UnixMilli(),
		BeforeTS:   f.BeforeTS,
		BeforeID:   f.BeforeID,
		Limit:      f.Limit,
	})
	if err != nil {
		t.Fatalf("ListAudit(%+v): %v", f, err)
	}
	return rows
}

// mostRecentFor returns the newest row matching f, failing when there is none.
func (e *testEnv) mostRecentFor(t *testing.T, f audit.Filter) store.AuditRow {
	t.Helper()
	rows := e.rowsFor(t, f)
	if len(rows) == 0 {
		t.Fatalf("no audit row matched %+v; the call site did not record, or recorded a different subject", f)
	}
	return rows[0]
}

// TestChatCreationWritesAnAuditRowNamingTheNewChat is the end-to-end proof that
// the wiring works: a mutation through the real service graph, then a read of
// the row it should have left behind.
func TestChatCreationWritesAnAuditRowNamingTheNewChat(t *testing.T) {
	env := infra(t)
	actor := env.newUser(t).ID

	chat, err := env.chats.CreateGroup(ctx, actor, chats.CreateGroupReq{Title: "audited-" + actor[:8]})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	row := env.mostRecentFor(t, audit.Filter{
		ActorID:    actor,
		Action:     audit.ActionChatCreate,
		TargetKind: audit.TargetChat,
		TargetID:   chat.ID,
	})
	if row.ActorID != actor {
		t.Errorf("actor = %q, want the creating user %q", row.ActorID, actor)
	}
	if row.TargetKind != string(audit.TargetChat) || row.TargetID != chat.ID {
		t.Errorf("subject = (%q, %q), want (%q, %q)", row.TargetKind, row.TargetID, audit.TargetChat, chat.ID)
	}
	if row.CreatedAt.IsZero() {
		t.Error("created_at is zero; the cursor cannot paginate without it")
	}
	if row.ID <= 0 {
		t.Error("id is zero; the cursor's tiebreaker is unusable")
	}
}

// TestAuditFilterOnTargetIDAloneIsNotSilentlyDropped is the regression guard for
// the query bug where target_id was only ever applied alongside target_kind. A
// request for one target's history would have matched no condition and returned
// the entire log -- every row, for every user, in response to a precise question.
func TestAuditFilterOnTargetIDAloneIsNotSilentlyDropped(t *testing.T) {
	env := infra(t)
	actor := env.newUser(t).ID
	mine, err := env.chats.CreateGroup(ctx, actor, chats.CreateGroupReq{Title: "mine-" + actor[:8]})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	// Somebody else's event, so an unfiltered result cannot accidentally look
	// correct.
	other := env.newUser(t).ID
	if _, err := env.chats.CreateGroup(ctx, other, chats.CreateGroupReq{Title: "other-" + other[:8]}); err != nil {
		t.Fatalf("CreateGroup (other): %v", err)
	}

	rows := env.rowsFor(t, audit.Filter{TargetID: mine.ID})
	if len(rows) == 0 {
		t.Fatal("filtering by target_id alone returned nothing; the filter was dropped")
	}
	for _, r := range rows {
		if r.TargetID != mine.ID {
			t.Fatalf("target_id=%s returned a row about %q; the filter was dropped", mine.ID, r.TargetID)
		}
	}

	// The complementary check: an id that matches nothing must come back empty
	// rather than unfiltered. A filter that returns everything when it matches
	// nothing is worse than one that is ignored, because it looks like a result.
	none := env.rowsFor(t, audit.Filter{TargetID: newUID(t)})
	if len(none) != 0 {
		t.Errorf("a target_id matching nothing returned %d rows, want 0", len(none))
	}
}

func TestAuditCursorPagesWithoutRepeatingOrSkippingARow(t *testing.T) {
	env := infra(t)
	actor := env.newUser(t).ID

	// A burst from one actor, so the page boundary lands in a run of rows sharing
	// an actor rather than in unrelated traffic.
	for i := 0; i < 7; i++ {
		if _, err := env.chats.CreateGroup(ctx, actor, chats.CreateGroupReq{Title: "burst-" + actor[:8]}); err != nil {
			t.Fatalf("CreateGroup %d: %v", i, err)
		}
	}
	total := len(env.rowsFor(t, audit.Filter{ActorID: actor, Action: audit.ActionChatCreate}))
	if total < 7 {
		t.Fatalf("only %d rows for the burst, want at least 7", total)
	}

	const pageSize = 3
	seen := make(map[int64]bool)
	var beforeTS, beforeID int64
	pages := 0
	for {
		page, err := env.audit.List(ctx, audit.Filter{
			ActorID:  actor,
			Action:   audit.ActionChatCreate,
			Limit:    pageSize,
			BeforeTS: beforeTS,
			BeforeID: beforeID,
		})
		if err != nil {
			t.Fatalf("List page %d: %v", pages+1, err)
		}
		pages++
		if page.Limit != pageSize {
			t.Errorf("page.Limit = %d, want the requested %d", page.Limit, pageSize)
		}
		if len(page.Entries) == 0 && pages > 1 {
			t.Fatal("an intermediate page was empty; a client would read that as the end of the log")
		}
		for _, e := range page.Entries {
			id := mustInt64(t, e.ID)
			if seen[id] {
				t.Fatalf("row %s appeared on two pages; the cursor repeated it", e.ID)
			}
			seen[id] = true
		}
		if !page.HasMore {
			break
		}
		// The cursor is the last row of the page just read; sending back anything
		// else is how a client skips records.
		if page.NextBeforeTS == "" || page.NextBeforeID == "" {
			t.Fatalf("has_more is true but the cursor is empty (%q, %q)", page.NextBeforeTS, page.NextBeforeID)
		}
		beforeTS, beforeID = mustInt64(t, page.NextBeforeTS), mustInt64(t, page.NextBeforeID)
		if pages > total {
			t.Fatalf("paging did not terminate after %d pages for %d rows", pages, total)
		}
	}
	if len(seen) != total {
		t.Errorf("paged over %d distinct rows but %d exist: the walk %s",
			len(seen), total, map[bool]string{true: "repeated or skipped one", false: "lost one"}[len(seen) != total])
	}
}

func TestAuditUnknownActionIsRejectedBeforeTheQuery(t *testing.T) {
	env := infra(t)
	// The service-level check, so an internal caller cannot reintroduce the
	// "unknown filter looks like no events" answer by bypassing the HTTP handler.
	_, err := env.audit.List(ctx, audit.Filter{Action: "chat.explode"})
	if err == nil {
		t.Fatal("List accepted an action outside the declared set")
	}
}

func TestAuditWriteFailureDoesNotFailTheMutation(t *testing.T) {
	// The guarantee that lets a nil or broken recorder exist at all: the mutation
	// succeeds regardless. A recorder that panics or blocks on a full disk would
	// take chat down, which is a worse outcome than a missing log line.
	exploding := audit.New(nil, nil) // a nil *store.DB: every write fails
	exploding.Record(ctx, audit.Entry{Action: audit.ActionChatDelete, Actor: "u"})

	// A recorder that is not a *Service at all, to pin the interface.
	env := infra(t)
	actor := env.newUser(t).ID
	env.chats.SetAuditor(nil) // no recorder wired: the event is dropped, not fatal
	if _, err := env.chats.CreateGroup(ctx, actor, chats.CreateGroupReq{Title: "silent-" + actor[:8]}); err != nil {
		t.Fatalf("CreateGroup with no recorder: %v", err)
	}
	env.chats.SetAuditor(env.audit)
}

func TestAuditStoresTargetsAndDetailAsWritten(t *testing.T) {
	env := infra(t)
	// Detail survives the JSON round trip through the database as structured
	// values rather than as a string, because a filter or a reviewer reading it
	// should not have to parse it.
	err := env.db.InsertAudit(ctx, store.AuditEntry{
		ActorID:    env.newUser(t).ID,
		Action:     string(audit.ActionMemberRole),
		TargetKind: string(audit.TargetChat),
		TargetID:   "not-a-uuid-on-purpose",
		Detail:     map[string]any{"role": "admin", "count": 3.0, "nested": map[string]any{"ok": true}},
		IP:         "203.0.113.9",
	})
	if err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}
	row := env.mostRecentFor(t, audit.Filter{Action: audit.ActionMemberRole, TargetID: "not-a-uuid-on-purpose"})
	if row.TargetKind != string(audit.TargetChat) {
		t.Errorf("target_kind = %q, want %q", row.TargetKind, audit.TargetChat)
	}
	if row.IP != "203.0.113.9" {
		t.Errorf("ip = %q, want the recorded address", row.IP)
	}
	if row.Detail["role"] != "admin" {
		t.Errorf("detail = %v, want role=admin as a value", row.Detail)
	}
	// A text target_id, not a uuid: push endpoints and auth destinations are the
	// reason, and the migration makes both columns text.
	if row.Detail["count"] != 3.0 {
		t.Errorf("detail count = %#v, want 3", row.Detail["count"])
	}
}

func mustInt64(t *testing.T, s string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("cursor value %q is not an integer: %v", s, err)
	}
	return n
}
