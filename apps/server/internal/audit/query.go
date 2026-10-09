package audit

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"bloom/server/internal/store"
)

// Filter is an audit-log read request. It mirrors store.AuditFilter, plus the
// validation this package owns: a caller may only ask for an action the system
// declares, because a filter on an unknown action can only ever return the empty
// set and reporting that as "no events" rather than a 400 would be a lie about
// whether the filter was understood.
type Filter struct {
	// ActorID is a user uuid. Required to be a uuid by the handler, which owns
	// the 400; this package only passes it through.
	ActorID string
	// Action is an exact action name, or "" for any.
	Action Action
	// TargetKind / TargetID filter on the subject; see store.AuditFilter.
	TargetKind TargetKind
	TargetID   string
	// Since is an inclusive lower bound on created_at, or the zero time.
	Since time.Time
	// BeforeTS / BeforeID are the opaque cursor from a previous page.
	BeforeTS int64
	BeforeID int64
	// Limit is the page size; zero or negative means the store default.
	Limit int
}

// Page is one page of entries plus the cursor that fetches the next one.
type Page struct {
	Entries []EntryDTO `json:"entries"`
	// NextBeforeTS / NextBeforeID are the cursor to send back as
	// ?before_ts=&before_id=. They are empty on the last page, which is the only
	// signal a caller needs: HasMore is derived from them.
	NextBeforeTS string `json:"next_before_ts,omitempty"`
	NextBeforeID string `json:"next_before_id,omitempty"`
	HasMore      bool   `json:"has_more"`
	// Limit is the page size actually applied, so a caller that asked for 10000
	// can see it was clamped instead of guessing from the row count.
	Limit int `json:"limit"`
}

// EntryDTO is one entry as the API returns it.
type EntryDTO struct {
	ID         string         `json:"id"`
	ActorID    string         `json:"actor_id,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
	Action     string         `json:"action"`
	TargetKind string         `json:"target_kind,omitempty"`
	TargetID   string         `json:"target_id,omitempty"`
	Detail     map[string]any `json:"detail"`
	IP         string         `json:"ip,omitempty"`
	CreatedAt  string         `json:"created_at"`
}

// ErrUnknownAction is returned for a filter naming an action the system does not
// declare, so the handler can answer 400 rather than an empty page.
var ErrUnknownAction = fmt.Errorf("audit: unknown action")

// ErrBadCursor is returned for a cursor missing one of its two halves. It is a
// caller error rather than an empty result: a partial cursor is not a page of
// nothing, it is a page the caller did not ask for.
var ErrBadCursor = fmt.Errorf("audit: before_ts and before_id must be sent together")

// List returns one page of entries newest first.
//
// It reads limit+1 rows to decide HasMore, which is the same trick the chat info
// endpoint uses (chats/groups.go): a COUNT over audit_log would be a second full
// pass, and for the unfiltered case -- the one an incident starts from -- that
// pass is over the whole table.
func (s *Service) List(ctx context.Context, f Filter) (*Page, error) {
	if f.Action != "" && !f.Action.IsKnown() {
		return nil, fmt.Errorf("%w: %q", ErrUnknownAction, string(f.Action))
	}
	// Checked here rather than only in the HTTP handler so that every caller gets
	// it, and rather than in the store because the store's int64 fields cannot
	// distinguish "unset" from "zero". A BeforeTS with a zero BeforeID compares
	// (created_at, id) < (ts, 0) and therefore matches nothing, which a client
	// paging forward would read as "the log ends here" -- the worst possible
	// answer to give someone mid-incident.
	if (f.BeforeTS > 0) != (f.BeforeID > 0) {
		return nil, ErrBadCursor
	}
	limit := f.Limit
	switch {
	case limit <= 0:
		limit = store.DefaultAuditLimit
	case limit > store.MaxAuditLimit:
		limit = store.MaxAuditLimit
	}

	rows, err := s.db.ListAudit(ctx, store.AuditFilter{
		ActorID:    f.ActorID,
		Action:     string(f.Action),
		TargetKind: string(f.TargetKind),
		TargetID:   f.TargetID,
		SinceMS:    unixMillis(f.Since),
		BeforeTS:   f.BeforeTS,
		BeforeID:   f.BeforeID,
		Limit:      limit + 1,
	})
	if err != nil {
		return nil, err
	}
	page := &Page{Entries: make([]EntryDTO, 0, limit), Limit: limit}
	if len(rows) > limit {
		page.HasMore = true
		rows = rows[:limit]
	}
	for _, r := range rows {
		page.Entries = append(page.Entries, dtoFor(r))
	}
	if page.HasMore && len(rows) > 0 {
		last := rows[len(rows)-1]
		page.NextBeforeTS = strconv.FormatInt(last.CreatedAt.UnixMilli(), 10)
		page.NextBeforeID = strconv.FormatInt(last.ID, 10)
	}
	return page, nil
}

func dtoFor(r store.AuditRow) EntryDTO {
	return EntryDTO{
		ID:         strconv.FormatInt(r.ID, 10),
		ActorID:    r.ActorID,
		SessionID:  r.SessionID,
		Action:     r.Action,
		TargetKind: r.TargetKind,
		TargetID:   r.TargetID,
		Detail:     r.Detail,
		IP:         r.IP,
		CreatedAt:  r.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
}

// unixMillis converts an optional timestamp to the store's millisecond bound,
// treating the zero time as "no bound" rather than as 1970.
func unixMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// ParseAction converts a query-string value to an Action, rejecting anything
// outside the declared set. Callers that want to accept the empty string pass ""
// through as "any".
func ParseAction(v string) (Action, error) {
	a := Action(strings.TrimSpace(v))
	if a == "" || a.IsKnown() {
		return a, nil
	}
	return "", fmt.Errorf("%w: %q", ErrUnknownAction, v)
}
