// Package gifs searches an external GIF provider on the server's behalf.
//
// The provider is chosen by configuration and the credential never leaves this
// process: a key shipped to the browser is a key anyone can lift and spend
// against the provider's bill. The client asks this server for results, and
// receives urls rather than bytes — it fetches the one it picks and uploads the
// result through the ordinary attachment path, so a sent GIF is a stored file
// like any other and nothing in the chat depends on the provider staying up.
//
// Every url a provider returns is vetted by safehttp before it leaves this
// package. The provider is a third party, and a url is a place for a third party
// to point; the client is going to fetch whatever it is handed. Validating here
// rather than in the client means the rule is one implementation, in one place,
// and it holds for every future consumer of these results.
package gifs

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"bloom/server/internal/safehttp"
)

// Result is one GIF, in a shape both providers can be normalised into.
//
// The two fields are separate renditions rather than one url used at two sizes:
// PreviewURL is deliberately the small one, because a results grid shows twenty
// of them at once and the full-size animation for all twenty is the difference
// between a picker that opens and one that fills a data centre.
type Result struct {
	// ID is the provider's own identifier, passed back untouched. It is not
	// trusted as an identifier for anything on this side -- it never reaches a
	// database key or a path -- it is here so a client can tell two results apart
	// while rendering them.
	ID         string `json:"id"`
	PreviewURL string `json:"preview_url"`
	MediaURL   string `json:"media_url"`
	Width      int32  `json:"width"`
	Height     int32  `json:"height"`
}

// flexInt is an int32 that accepts either spelling of a JSON number.
//
// Giphy quotes width/height in some renditions and not in others -- within a
// single response, images.original carries strings while images.downsized carries
// numbers -- so a plain int32 decodes the first few results and then fails the
// whole search on the next one. Both spellings mean the same number; a value that
// is neither is an error rather than a silent zero, because a zero width becomes
// an empty aspect ratio and a grid tile with no shape.
type flexInt int32

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" || s == "" {
		*f = 0
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("gifs: %q is not a number", s)
	}
	*f = flexInt(n)
	return nil
}

// Aspect renders width:height as a CSS aspect-ratio value, or "" when the
// dimensions are unknown. A grid of fixed-ratio cells that collapses when one
// result has no dimensions is worse than a uniform square, so an unknown ratio
// falls back to the caller's own layout rather than to a guess.
func (r Result) Aspect() string {
	if r.Width <= 0 || r.Height <= 0 {
		return ""
	}
	return strconv.FormatInt(int64(r.Width), 10) + " / " + strconv.FormatInt(int64(r.Height), 10)
}

// Provider is one search backend. Both implementations return the same shape so
// the HTTP layer and the client never learn which provider is configured.
type Provider interface {
	Search(ctx context.Context, q string) ([]Result, error)
}

// maxResults caps a response. It is a bound on the provider's answer rather than
// on ours: both APIs will happily return a hundred, and every one of them costs
// a fetch in the client. The picker shows a screenful.
const maxResults = 24

// ErrNotConfigured means no provider is set. It is distinct from a search that
// found nothing, and the HTTP layer maps it to 404 so the client hides the tab
// rather than showing an empty result set that looks like a failed query.
var ErrNotConfigured = fmt.Errorf("gifs: no provider configured")

// ErrQueryRequired means the caller sent nothing to search for.
var ErrQueryRequired = fmt.Errorf("gifs: a query is required")

// New returns the configured provider, or ErrNotConfigured.
//
// An unrecognised name is not passed through as nil: config.Load already
// rejects it, so reaching here with one means the two disagree, and answering
// "not configured" would report a typo as a disabled feature.
func New(name, apiKey string) (Provider, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "":
		return nil, ErrNotConfigured
	case "tenor":
		if apiKey == "" {
			return nil, ErrNotConfigured
		}
		return &tenor{baseProvider{key: apiKey, httpc: newHTTPClient()}}, nil
	case "giphy":
		if apiKey == "" {
			return nil, ErrNotConfigured
		}
		return &giphy{baseProvider{key: apiKey, httpc: newHTTPClient()}}, nil
	default:
		return nil, fmt.Errorf("%w: unknown provider %q", ErrNotConfigured, name)
	}
}

// searchTimeout bounds one provider call. It is short because the picker is
// interactive: a user who types and sees nothing for ten seconds types something
// else, and the request they abandoned is still holding a connection.
const searchTimeout = 6 * time.Second

// newHTTPClient builds the client used to talk to the provider API.
//
// Redirects are refused rather than followed. The provider's API host is fixed
// and configured, so a redirect is not expected; one appearing would mean either
// a misconfiguration or a compromised provider, and neither is a reason to
// re-point the request at a host nobody vetted. Following it would also undo the
// url checking below, which looks at the url it was handed and not at where the
// response says to go next.
//
// Proxy is nil for the same reason as the webhook client: a proxy is a host that
// no address check ever sees.
func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: searchTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:   4 * time.Second,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          8,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: searchTimeout,
		},
	}
}

// maxBodyBytes caps how much of a provider response is read. The response is a
// JSON document we asked for; anything past this is either a mistake or an
// attempt to make the server hold a buffer, and either way the search fails.
const maxBodyBytes = 4 << 20

// fetch runs one provider request and decodes the body into out.
//
// The host is a constant in this package rather than anything the response can
// influence, so the request itself cannot be aimed anywhere. safehttp is applied
// to what comes *back*, which is the part a provider actually controls.
func (p *baseProvider) fetch(ctx context.Context, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := p.httpc.Do(req)
	if err != nil {
		return fmt.Errorf("gifs: provider request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gifs: provider returned %d", resp.StatusCode)
	}
	body := io.LimitReader(resp.Body, maxBodyBytes)
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return fmt.Errorf("gifs: decoding provider response: %w", err)
	}
	return nil
}

// baseProvider holds what both implementations share.
type baseProvider struct {
	key   string
	httpc *http.Client
}

// vetted is the last step every result passes through before it is returned.
//
// It exists because a result is two urls chosen by the provider, and a client
// will fetch them. A provider that answered with "http://169.254.169.254/" would
// otherwise be believed. Both urls are dropped rather than returned blank if they
// fail, because a result with no url is not a result, and silently handing back
// an empty string would put the failure somewhere less obvious than here.
func vetted(r Result) (Result, bool) {
	for _, u := range []string{r.PreviewURL, r.MediaURL} {
		if u == "" {
			continue
		}
		if err := safehttp.ValidatePublicURL(context.Background(), u); err != nil {
			return Result{}, false
		}
	}
	if r.PreviewURL == "" && r.MediaURL == "" {
		return Result{}, false
	}
	return r, true
}

// trim applies the result cap after vetting, not before, so a provider cannot
// push the useful results past the cap by padding the response with junk.
func trim(rs []Result) []Result {
	if len(rs) > maxResults {
		rs = rs[:maxResults]
	}
	return rs
}

// normalizeQuery trims the search term and reports whether anything is left.
//
// Both adapters use it rather than checking for "" themselves, because a term of
// spaces is the same absence and would otherwise be forwarded as a
// browse-everything query — a different request with a different cost, sent
// because the caller sent whitespace.
func normalizeQuery(q string) (string, bool) {
	q = strings.TrimSpace(q)
	return q, q != ""
}

// queryEscape is here so neither adapter has to remember that a search term goes
// into a query string.
func queryEscape(s string) string { return url.QueryEscape(s) }
