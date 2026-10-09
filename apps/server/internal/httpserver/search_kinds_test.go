package httpserver

import (
	"strings"
	"testing"

	"bloom/server/internal/messages"
)

// TestSearchKindsCoversEveryStoredKind is the guard on the bug this file used
// to have. searchKinds is the only place GET /v1/search/messages decides
// whether a kind filter is legal, so a kind that is stored, indexed by
// search_tsv and returned by the client as a filter chip but absent here fails
// with a 400.
//
// That is exactly what happened to GIFs: migration 0021 added {gif,file,name}
// to search_tsv and gif_test.go asserts GlobalSearch(..., "gif", ...) finds it,
// but the handler's allowlist never gained "gif". Nothing caught it because the
// search tests call the service layer directly and never pass through this
// handler.
func TestSearchKindsCoversEveryStoredKind(t *testing.T) {
	for _, kind := range messages.StoredMessageKinds() {
		if _, ok := searchKinds[kind]; !ok {
			t.Errorf("stored message kind %q is not filterable: searchKinds would 400", kind)
		}
	}
}

// TestSearchKindsHasNoStrays is the other direction: every non-empty entry must
// be a kind the column can actually hold, or the filter is a request that can
// only ever match nothing.
func TestSearchKindsHasNoStrays(t *testing.T) {
	stored := make(map[string]bool)
	for _, kind := range messages.StoredMessageKinds() {
		stored[kind] = true
	}
	for filter, kind := range searchKinds {
		if filter == "" {
			if kind != "" {
				t.Errorf(`the no-filter entry maps to %q, want ""`, kind)
			}
			continue
		}
		if !stored[kind] {
			t.Errorf("searchKinds[%q] = %q, which is not a stored message kind", filter, kind)
		}
		if filter != kind {
			t.Errorf("searchKinds[%q] rewrites to %q; every kind currently filters 1:1", filter, kind)
		}
	}
}

// TestSearchKindListExcludesEmpty guards the error message's rendering: "" is the
// no-filter entry, so leaking it into the 400 text would advertise a kind the
// API cannot filter on, and a doubled separator is the tell that it did.
func TestSearchKindListExcludesEmpty(t *testing.T) {
	got := searchKindList()
	if got == "" {
		t.Fatal("searchKindList() is empty")
	}
	parts := strings.Split(got, ", ")
	for i, part := range parts {
		if part == "" {
			t.Errorf("searchKindList() = %q has an empty entry at position %d", got, i)
		}
	}
	for _, kind := range messages.StoredMessageKinds() {
		if !strings.Contains(got, kind) {
			t.Errorf("searchKindList() = %q, omits stored kind %q", got, kind)
		}
	}
}
