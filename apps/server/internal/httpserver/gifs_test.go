package httpserver

// The GIF route's whole contract with the client is its status codes, because the
// client decides whether to show the tab based on them. In particular 404 has to
// mean "this deployment has no provider" and never "that search found nothing" —
// the two are indistinguishable to a client that only sees an empty list.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"bloom/server/internal/gifs"
)

type stubGifs struct {
	results []gifs.Result
	err     error
	got     string
}

func (s *stubGifs) Search(_ context.Context, q string) ([]gifs.Result, error) {
	s.got = q
	return s.results, s.err
}

func gifRequest(t *testing.T, p gifs.Provider, query string) *httptest.ResponseRecorder {
	t.Helper()
	h := &Handlers{deps: &Deps{Gifs: p}}
	r := httptest.NewRequest(http.MethodGet, "/v1/gifs", nil)
	if query != "" {
		r = httptest.NewRequest(http.MethodGet, "/v1/gifs?q="+query, nil)
	}
	rec := httptest.NewRecorder()
	h.gifSearch(rec, r)
	return rec
}

func TestGifSearchReturnsResults(t *testing.T) {
	p := &stubGifs{results: []gifs.Result{{
		ID: "a", PreviewURL: "https://p.example/a.gif", MediaURL: "https://m.example/a.gif",
		Width: 480, Height: 270,
	}}}
	rec := gifRequest(t, p, "cat")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if p.got != "cat" {
		t.Errorf("provider got q=%q, want %q", p.got, "cat")
	}
	var body struct {
		Results []gifs.Result `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decoding: %v", err)
	}
	if len(body.Results) != 1 || body.Results[0].ID != "a" {
		t.Errorf("results = %+v, want the one result", body.Results)
	}
}

func TestGifSearchEmptyResultsIsAnArray(t *testing.T) {
	// An empty JSON array, never null: the client iterates the field without a
	// guard, and "no matches" is a normal answer rather than an absence.
	rec := gifRequest(t, &stubGifs{results: nil}, "cat")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != `{"results":[]}` {
		t.Errorf("body = %s, want an empty array rather than null", got)
	}
}

func TestGifSearchRequiresAQuery(t *testing.T) {
	p := &stubGifs{err: gifs.ErrQueryRequired}
	if rec := gifRequest(t, p, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("no query: status %d, want 400", rec.Code)
	}
}

func TestGifSearchUnconfiguredIs404(t *testing.T) {
	// This is the signal the client hides the tab on, so it has to be
	// distinguishable from a search that found nothing.
	p := &stubGifs{err: gifs.ErrNotConfigured}
	if rec := gifRequest(t, p, "cat"); rec.Code != http.StatusNotFound {
		t.Errorf("unconfigured: status %d, want 404", rec.Code)
	}
}

func TestGifSearchWithNoServiceIs404(t *testing.T) {
	// Unwired is the same answer as unconfigured: to a caller there is no
	// difference between "this build has no GIF picker" and "this deployment has
	// none configured".
	h := &Handlers{deps: &Deps{}}
	rec := httptest.NewRecorder()
	h.gifSearch(rec, httptest.NewRequest(http.MethodGet, "/v1/gifs?q=cat", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unwired: status %d, want 404", rec.Code)
	}
}

func TestGifSearchProviderFailureIs502(t *testing.T) {
	// A provider that is down or rate-limiting is a bad gateway, and the message
	// is generic because the provider's own error text can name its internals.
	rec := gifRequest(t, &stubGifs{err: errors.New("gifs: provider returned 429")}, "cat")
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502", rec.Code)
	}
	if body := rec.Body.String(); json.Valid([]byte(body)) == false {
		t.Errorf("body %s is not JSON", body)
	}
}

func TestGifSearchCapsTheQueryLength(t *testing.T) {
	// The term is bounded here rather than trusting the provider to reject an
	// over-long one, so a paste of a whole document cannot become a request.
	p := &stubGifs{}
	long := ""
	for i := 0; i < gifSearchQueryLen*2; i++ {
		long += "a"
	}
	if rec := gifRequest(t, p, long); rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if len(p.got) > gifSearchQueryLen {
		t.Errorf("provider got a %d-character query, want it capped at %d", len(p.got), gifSearchQueryLen)
	}
}
