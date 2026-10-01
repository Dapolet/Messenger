package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"bloom/server/internal/audit"
	"bloom/server/internal/config"
	"bloom/server/internal/observability"
	"bloom/server/internal/store"
)

// authedAuditRequest builds the audit handler with a caller already past
// requireAuth, by seeding the same context key the middleware sets. Going
// through the middleware would need a live auth service, a database and Redis,
// none of which the thing under test -- the allowlist decision and the query
// parameter validation -- depends on.
func authedAuditRequest(t *testing.T, userID string, admins []string, query string) *httptest.ResponseRecorder {
	t.Helper()
	h := &Handlers{deps: &Deps{
		Config:  &config.Config{AppEnv: "test", AuditAdmins: admins},
		Metrics: observability.NewMetrics(),
		Audit:   audit.New(nil, nil),
	}}
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/audit"+query, nil)
	req.RemoteAddr = "10.0.0.7:51000"
	req = req.WithContext(context.WithValue(req.Context(), ctxUser{}, &store.User{ID: userID}))
	rec := httptest.NewRecorder()
	h.auditList(rec, req)
	return rec
}

const adminOne = "11111111-1111-1111-1111-111111111111"
const adminTwo = "22222222-2222-2222-2222-222222222222"

func TestAuditListRejectsEveryCallerOutsideTheAllowlist(t *testing.T) {
	// The log describes every account's history, so the gate is a named allowlist
	// and nothing else. Three ways to be on the wrong side of it, each of which
	// used to be plausible: nobody configured, someone configured but not listed,
	// and no caller at all.
	for name, tc := range map[string]struct {
		userID string
		admins []string
	}{
		"an empty allowlist authorizes nobody": {userID: adminOne, admins: nil},
		"a user who is not listed":             {userID: adminOne, admins: []string{adminTwo}},
		"no caller identity at all":            {userID: "", admins: []string{adminOne}},
	} {
		t.Run(name, func(t *testing.T) {
			rec := authedAuditRequest(t, tc.userID, tc.admins, "")
			if rec.Code != http.StatusForbidden {
				t.Errorf("status = %d, want 403 (body %s)", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAuditListRejectsAMalformedFilterRatherThanReturningAnEmptyPage(t *testing.T) {
	// Every one of these used to be a way to ask a question the endpoint could not
	// represent. Silently dropping the filter and returning the newest rows would
	// be the worst answer: it looks like a result, during an incident, and is
	// about the wrong events.
	for name, query := range map[string]string{
		"an action the system does not declare": "?action=chat.deletes",
		"an action that is only a target kind":  "?action=chat",
		"an action with the wrong case":         "?action=LOGIN",
		"a non-uuid actor":                      "?actor_id=not-a-uuid",
		"a non-uuid target":                     "?target_id=not-a-uuid",
		"a since that is not a timestamp":       "?since=yesterday",
		"a since that is a date alone":          "?since=2026-03-04",
		"a negative before_ts":                  "?before_ts=-1&before_id=1",
		"a non-numeric before_id":               "?before_ts=1740000000000&before_id=abc",
		// A cursor missing one half compares against a zero on the other and
		// matches nothing, which reads to a paging client as "the log ends here".
		"a cursor with no id":        "?before_ts=1740000000000",
		"a cursor with no timestamp": "?before_id=1",
	} {
		t.Run(name, func(t *testing.T) {
			rec := authedAuditRequest(t, adminOne, []string{adminOne}, query)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400 (body %s)", query, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAuditListResponseShapeIsDocumented(t *testing.T) {
	// The page always carries entries and limit, even when empty, so a client
	// does not have to distinguish "no events" from "no such key". next_before_*
	// are omitempty because their absence is the last-page signal.
	var page audit.Page
	if err := json.Unmarshal([]byte(`{"entries":[],"limit":50,"has_more":false}`), &page); err != nil {
		t.Fatalf("the documented empty page does not decode: %v", err)
	}
	if page.Entries == nil {
		t.Error("entries decoded as null, want an empty array")
	}
	if page.Limit != 50 || page.HasMore {
		t.Errorf("page = %+v, want limit 50 and no more pages", page)
	}
	if page.NextBeforeTS != "" || page.NextBeforeID != "" {
		t.Errorf("last page carries a cursor (%q, %q); that is what makes clients loop forever",
			page.NextBeforeTS, page.NextBeforeID)
	}
}

func TestAuditListRejectsBeforeTheHandlerWhenTheServiceWould(t *testing.T) {
	// Belt and braces: the handler checks the cursor pair, and so does the
	// service, so a future internal caller cannot reintroduce the empty-page bug
	// by skipping the HTTP layer.
	s := audit.New(nil, nil)
	if _, err := s.List(context.Background(), audit.Filter{BeforeTS: 1740000000000}); err == nil {
		t.Error("a half cursor was accepted by the service")
	}
}
