package gifs

// Two things are worth proving here and neither is the HTTP plumbing.
//
// The first is normalisation: two providers with two different JSON shapes have
// to produce the same Result, or everything downstream is provider-aware.
//
// The second is that a provider cannot smuggle a URL past the vetting step. A
// provider is a third party whose JSON this server parses and whose strings this
// server hands to a client that will fetch them, so a response containing
// "http://169.254.169.254/" has to produce a dropped result rather than a
// returned one.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// staticTransport answers every request with one canned body.
//
// This is how the adapters are tested without touching either real API and
// without giving them a base-url field: the adapters build their real endpoint
// from a constant host, and the transport simply ignores where the request was
// going. So the endpoint construction is still exercised, and no test-only
// knob exists in production code for someone to reconfigure by accident.
type staticTransport struct {
	body string
}

func (t staticTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(req.URL.Scheme, "http") {
		return nil, errBadScheme
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(t.body)),
		Request:    req,
	}, nil
}

var errBadScheme = errors.New("test transport only answers http")

// tenorWithResponse and giphyWithResponse build each adapter over a fixed
// response body.
func tenorWithResponse(t *testing.T, body string) Provider {
	t.Helper()
	return &tenor{baseProvider{key: "test-key", httpc: &http.Client{
		Transport: staticTransport{body},
		Timeout:   searchTimeout,
	}}}
}

func giphyWithResponse(t *testing.T, body string) Provider {
	t.Helper()
	return &giphy{baseProvider{key: "test-key", httpc: &http.Client{
		Transport: staticTransport{body},
		Timeout:   searchTimeout,
	}}}
}

func TestTenorNormalisesToResult(t *testing.T) {
	body := `{"results":[
      {"id":"abc123","media_formats":{
        "gif":{"url":"https://media.tenor.com/abc/gif","width":480,"height":270},
        "tinygif":{"url":"https://media.tenor.com/abc/tiny","width":100,"height":56}}},
      {"id":"only-tiny","media_formats":{
        "tinygif":{"url":"https://media.tenor.com/t/tiny","width":100,"height":56}}}
    ]}`
	p := tenorWithResponse(t, body)
	got, err := p.Search(context.Background(), "cat")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	// The second result has only a small rendition and is still returned: a
	// result with just a preview animates in the grid, and dropping it would be a
	// silent data loss the caller cannot see.
	if len(got) != 2 {
		t.Fatalf("results = %d, want 2: %+v", len(got), got)
	}
	first := got[0]
	if first.ID != "abc123" || first.MediaURL != "https://media.tenor.com/abc/gif" ||
		first.PreviewURL != "https://media.tenor.com/abc/tiny" {
		t.Errorf("first result = %+v, want the id and both renditions", first)
	}
	if first.Width != 480 || first.Height != 270 {
		t.Errorf("dimensions = %dx%d, want 480x270", first.Width, first.Height)
	}
	if got[1].MediaURL != "" {
		t.Errorf("a result with no gif rendition got media_url %q", got[1].MediaURL)
	}
}

func TestGiphyNormalisesToResult(t *testing.T) {
	body := `{"data":[
      {"id":"xyz789","images":{
        "downsized_medium":{"url":"https://media.giphy.com/xyz/m.gif","width":480,"height":270},
        "fixed_height_small":{"url":"https://media.giphy.com/xyz/s.gif","width":100,"height":56}}}
    ]}`
	p := giphyWithResponse(t, body)
	got, err := p.Search(context.Background(), "dog")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("results = %d, want 1", len(got))
	}
	r := got[0]
	if r.ID != "xyz789" || r.MediaURL != "https://media.giphy.com/xyz/m.gif" {
		t.Errorf("result = %+v, want the downsized rendition", r)
	}
	if r.PreviewURL != "https://media.giphy.com/xyz/s.gif" {
		t.Errorf("preview = %q, want the small rendition", r.PreviewURL)
	}
}

// Giphy quotes width/height in some renditions and not in others -- within one
// response, not even between renditions of the same result. This is the shape
// that returned 0 results against the live API with a working key, so the mixed
// spelling is the case that matters: a body that is all strings, all numbers, or
// a mix of the two has to decode.
func TestGiphyAcceptsQuotedAndBareDimensions(t *testing.T) {
	for name, body := range map[string]string{
		"all quoted": `{"data":[{"id":"q1","images":{
          "downsized_medium":{"url":"https://media.giphy.com/q/m.gif","width":"480","height":"270"},
          "fixed_height_small":{"url":"https://media.giphy.com/q/s.gif","width":"100","height":"56"}}}]}`,
		"mixed": `{"data":[{"id":"m1","images":{
          "original":{"url":"https://media.giphy.com/m/o.gif","width":"480","height":"480"},
          "downsized_medium":{"url":"https://media.giphy.com/m/m.gif","width":480,"height":270},
          "fixed_height_small":{"url":"https://media.giphy.com/m/s.gif","width":"100","height":"56"}}}]}`,
		"quoted floats rejected as unparseable rather than silently zeroed": `{"data":[{"id":"f1","images":{
          "downsized_medium":{"url":"https://media.giphy.com/f/m.gif","width":"480.5","height":"270"},
          "fixed_height_small":{"url":"https://media.giphy.com/f/s.gif","width":"100","height":"56"}}}]}`,
	} {
		p := giphyWithResponse(t, body)
		got, err := p.Search(context.Background(), "dog")

		if name == "quoted floats rejected as unparseable rather than silently zeroed" {
			if err == nil {
				t.Errorf("%s: err = nil, want a decode error", name)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: Search: %v", name, err)
			continue
		}
		if len(got) != 1 {
			t.Errorf("%s: results = %d, want 1", name, len(got))
			continue
		}
		if got[0].Width == 0 || got[0].Height == 0 {
			t.Errorf("%s: dimensions = %dx%d, want the quoted numbers decoded", name, got[0].Width, got[0].Height)
		}
	}
}

// The point of the vetting step: a provider that answers with an internal address
// must produce a dropped result, not a returned one.
func TestProvidersDropResultsWithNonPublicURLs(t *testing.T) {
	for name, body := range map[string]string{
		"tenor http media": `{"results":[{"id":"a","media_formats":{
          "gif":{"url":"http://media.tenor.com/a.gif","width":1,"height":1},
          "tinygif":{"url":"http://media.tenor.com/a.gif","width":1,"height":1}}}]}`,
		"tenor metadata": `{"results":[{"id":"a","media_formats":{
          "gif":{"url":"https://169.254.169.254/latest/meta-data/","width":1,"height":1},
          "tinygif":{"url":"https://media.tenor.com/a.gif","width":1,"height":1}}}]}`,
		"giphy loopback": `{"data":[{"id":"a","images":{
          "downsized_medium":{"url":"https://127.0.0.1/x.gif","width":1,"height":1},
          "fixed_height_small":{"url":"https://127.0.0.1/x.gif","width":1,"height":1}}}]}`,
	} {
		var p Provider
		if strings.Contains(name, "giphy") {
			p = giphyWithResponse(t, body)
		} else {
			p = tenorWithResponse(t, body)
		}
		got, err := p.Search(context.Background(), "cat")
		if err != nil {
			t.Errorf("%s: Search: %v", name, err)
			continue
		}
		if len(got) != 0 {
			t.Errorf("%s: results = %+v, want the non-public url dropped", name, got)
		}
	}
}

func TestProvidersDropResultsWithNoURLs(t *testing.T) {
	// A result the client cannot fetch is not a result. Returning it would push
	// the failure into the browser, where it looks like a broken image.
	body := `{"results":[{"id":"a","media_formats":{
      "gif":{"url":"","width":1,"height":1},
      "tinygif":{"url":"","width":1,"height":1}}}]}`
	got, err := tenorWithResponse(t, body).Search(context.Background(), "cat")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("results = %+v, want a result with no url dropped", got)
	}
}

func TestSearchRequiresAQuery(t *testing.T) {
	// An empty query would be a browse-everything call, which is a different
	// feature with different cost, so it is refused rather than quietly widened.
	if _, err := tenorWithResponse(t, `{"results":[]}`).Search(context.Background(), ""); err != ErrQueryRequired {
		t.Errorf("empty query = %v, want ErrQueryRequired", err)
	}
	if _, err := giphyWithResponse(t, `{"data":[]}`).Search(context.Background(), "  "); err != ErrQueryRequired {
		t.Errorf("blank query = %v, want ErrQueryRequired", err)
	}
}

func TestResultsAreCapped(t *testing.T) {
	// Many results each cost a fetch in the client, so the cap is real.
	var items []string
	for i := 0; i < maxResults+10; i++ {
		items = append(items, `{"id":"a","media_formats":{"gif":{"url":"https://media.tenor.com/a.gif","width":1,"height":1}}}`)
	}
	body := `{"results":[` + strings.Join(items, ",") + `]}`
	got, err := tenorWithResponse(t, body).Search(context.Background(), "cat")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != maxResults {
		t.Errorf("results = %d, want the cap of %d", len(got), maxResults)
	}
}

func TestNewReportsUnconfigured(t *testing.T) {
	if _, err := New("", ""); err != ErrNotConfigured {
		t.Errorf("no provider = %v, want ErrNotConfigured", err)
	}
	// A provider name with no key is not configured either: the tab would render
	// and every search would fail, which is worse than hiding it.
	if _, err := New("tenor", ""); err != ErrNotConfigured {
		t.Errorf("tenor with no key = %v, want ErrNotConfigured", err)
	}
	if _, err := New("nonsense", "k"); !strings.Contains(err.Error(), "unknown provider") {
		t.Errorf("unknown provider = %v, want it to say so", err)
	}
	if _, err := New("TENOR", "k"); err != nil {
		t.Errorf("provider name case = %v, want it accepted", err)
	}
}

func TestAspect(t *testing.T) {
	// Unknown dimensions return "" rather than a guess: a grid whose cells
	// collapse on one result looks broken, and the caller falls back to its own
	// layout.
	if got := (Result{Width: 480, Height: 270}).Aspect(); got != "480 / 270" {
		t.Errorf("aspect = %q, want %q", got, "480 / 270")
	}
	for _, r := range []Result{{}, {Width: 480}, {Height: 270}, {Width: -1, Height: 2}} {
		if got := r.Aspect(); got != "" {
			t.Errorf("Aspect(%+v) = %q, want empty", r, got)
		}
	}
}

func TestResultJSONShape(t *testing.T) {
	// The field names are the client's contract, so they are pinned here rather
	// than left to whatever the struct is renamed to.
	b, err := json.Marshal(Result{ID: "x", PreviewURL: "p", MediaURL: "m", Width: 2, Height: 1})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{`"id"`, `"preview_url"`, `"media_url"`, `"width"`, `"height"`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("marshalled result %s is missing %s", b, key)
		}
	}
}
