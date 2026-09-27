package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"bloom/server/internal/config"
	"bloom/server/internal/observability"
)

// bareRouter builds a router with only the pieces NewRouter dereferences during
// construction, plus a Checker.
//
// Every service is left nil. That is enough because requireAuth
// short-circuits on a missing bearer token before it ever touches deps.Auth, so
// the whole auth gate can be exercised without a database, Redis or a running
// gateway. Nothing may get past that gate here: chi's Recoverer re-panics after
// logging, so a handler reached with a nil dependency would take the whole test
// binary down rather than failing one case.
func bareRouter(t *testing.T, appEnv string) http.Handler {
	t.Helper()
	return NewRouter(&Deps{
		Config:  &config.Config{AppEnv: appEnv},
		Metrics: observability.NewMetrics(),
		// No dependency probes, so /healthz and /readyz answer 200 without a
		// database. The dependency-failure path has its own test in the
		// observability package.
		Checker: observability.NewChecker(),
	})
}

func do(h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "10.0.0.7:51000"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ---- middleware ------------------------------------------------------------

// realIPWith builds the middleware against a config whose trusted-proxy list is
// the given comma-separated spec, so each case states its own trust boundary.
func realIPWith(t *testing.T, trustedProxies string, inner http.Handler) http.Handler {
	t.Helper()
	t.Setenv("BLOOM_TRUSTED_PROXIES", trustedProxies)
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() with BLOOM_TRUSTED_PROXIES=%q: %v", trustedProxies, err)
	}
	return realIP(cfg)(inner)
}

func TestRealIPIgnoresForwardedHeaderFromAnUntrustedPeer(t *testing.T) {
	// The header is attacker-controlled, and every rate limiter in the auth
	// service is keyed on this value. Believing it from any peer let a caller
	// mint an unlimited number of identities and walk past the OTP request and
	// verify ceilings, so it is now honoured only from a configured proxy.
	var seen string
	record := func(_ http.ResponseWriter, r *http.Request) {
		seen = (&Handlers{}).ip(r)
	}
	// 10.0.0.7 is the peer here and it is deliberately outside the trust list.
	h := realIPWith(t, "192.168.0.0/16", http.HandlerFunc(record))

	req0 := httptest.NewRequest(http.MethodGet, "/", nil)
	req0.RemoteAddr = "10.0.0.7:51000"
	h.ServeHTTP(httptest.NewRecorder(), req0)
	if seen != "10.0.0.7" {
		t.Errorf("without the header ip = %q, want the RemoteAddr host 10.0.0.7", seen)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.7:51000"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "10.0.0.7" {
		t.Errorf("spoofed header from an untrusted peer gave ip = %q, want the peer 10.0.0.7", seen)
	}
}

func TestRealIPWithNoConfiguredProxiesIgnoresTheHeaderEntirely(t *testing.T) {
	// The fail-closed default. A deployment with no proxy still needs a usable
	// client address, and it gets the connection's own; it never believes a
	// header nobody vouched for.
	var seen string
	h := realIPWith(t, "", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = (&Handlers{}).ip(r)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.7:51000"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "10.0.0.7" {
		t.Errorf("ip = %q, want the peer 10.0.0.7 with no trusted proxies configured", seen)
	}
}

func TestRealIPBelievesTheHeaderFromATrustedProxy(t *testing.T) {
	var seen string
	h := realIPWith(t, "10.0.0.0/8, 127.0.0.1", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = (&Handlers{}).ip(r)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.7:51000"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "203.0.113.9" {
		t.Errorf("ip = %q, want the forwarded client 203.0.113.9", seen)
	}

	// A single bare address in the list is a single-host trust entry.
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "127.0.0.1:51000"
	req2.Header.Set("X-Forwarded-For", "203.0.113.10")
	h.ServeHTTP(httptest.NewRecorder(), req2)
	if seen != "203.0.113.10" {
		t.Errorf("ip = %q, want 203.0.113.10 from the bare-address proxy entry", seen)
	}
}

func TestRealIPTakesTheLeftmostForwardedEntryAndStripsThePort(t *testing.T) {
	var seen string
	h := realIPWith(t, "10.0.0.0/8", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = (&Handlers{}).ip(r)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.7:51000"
	// A chain of proxies, the leftmost being the original client.
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 10.1.1.1, 10.2.2.2")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "198.51.100.7" {
		t.Errorf("ip = %q, want the leftmost entry 198.51.100.7", seen)
	}

	// An IPv6 RemoteAddr keeps its host, brackets and port removed.
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.RemoteAddr = "[2001:db8::1]:51000"
	h.ServeHTTP(httptest.NewRecorder(), req2)
	if seen != "2001:db8::1" {
		t.Errorf("ip = %q, want 2001:db8::1", seen)
	}

	// A bare address with no port is passed through untouched rather than
	// being blanked by the SplitHostPort error path.
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	req3.RemoteAddr = "192.0.2.5"
	h.ServeHTTP(httptest.NewRecorder(), req3)
	if seen != "192.0.2.5" {
		t.Errorf("ip = %q, want 192.0.2.5", seen)
	}
}

func TestRealIPFallsBackWhenTheForwardedEntryIsUnparseable(t *testing.T) {
	// A proxy that rewrites the header with a port, a hostname or junk would
	// otherwise make that string the rate-limit key -- one shared bucket for all
	// such traffic, or worse, an attacker-chosen key. The connection address is
	// the safe answer.
	for _, junk := range []string{"not-an-ip", "198.51.100.7:443", "example.com", "", "   "} {
		var seen string
		h := realIPWith(t, "10.0.0.0/8", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			seen = (&Handlers{}).ip(r)
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "10.0.0.7:51000"
		req.Header.Set("X-Forwarded-For", junk)
		h.ServeHTTP(httptest.NewRecorder(), req)
		if seen != "10.0.0.7" {
			t.Errorf("X-Forwarded-For=%q gave ip = %q, want the peer 10.0.0.7", junk, seen)
		}
	}
}

func TestRealIPTrustsAV6Proxy(t *testing.T) {
	var seen string
	h := realIPWith(t, "2001:db8::/32", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = (&Handlers{}).ip(r)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "[2001:db8::1]:51000"
	req.Header.Set("X-Forwarded-For", "2001:db8:aaaa::7")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "2001:db8:aaaa::7" {
		t.Errorf("ip = %q, want the forwarded v6 client 2001:db8:aaaa::7", seen)
	}
}

func TestHandlersIPIsEmptyWhenRealIPDidNotRun(t *testing.T) {
	// Every request the router serves goes through realIP, so this only
	// matters for a handler invoked directly. Returning "" rather than the raw
	// RemoteAddr means a missing value cannot be mistaken for a real address by
	// a rate limiter keying on it.
	if got := (&Handlers{}).ip(httptest.NewRequest(http.MethodGet, "/", nil)); got != "" {
		t.Errorf("ip() without realIP = %q, want empty", got)
	}
}

func TestSecurityHeadersArePresentOnEveryResponse(t *testing.T) {
	rec := do(bareRouter(t, "production"), http.MethodGet, "/healthz", nil)

	// nosniff matters because the API serves user-controlled attachment bytes
	// back with a client-supplied content type; DENY matters because the same
	// origin renders a web UI.
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
		// blob: and data: are the two schemes the renderer needs for object URLs
		// and inline avatars; a stricter policy silently breaks media.
		"Content-Security-Policy": "default-src 'self'; img-src 'self' blob: data:",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
}

func TestSecurityHeadersApplyToErrorResponsesToo(t *testing.T) {
	// The headers are set before the handler runs, so a 401 still carries them.
	// A header dropped on the error path is how a strict policy ends up only
	// half-applied.
	rec := do(bareRouter(t, "production"), http.MethodGet, "/v1/me", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Error("401 response is missing X-Frame-Options")
	}
}

func TestDevCORSReflectsTheOriginOutsideProduction(t *testing.T) {
	rec := do(bareRouter(t, "development"), http.MethodGet, "/v1/me", map[string]string{
		"Origin": "http://localhost:5173",
	})

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Errorf("Allow-Origin = %q, want the request origin reflected", got)
	}
	if rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Error("Allow-Credentials not set")
	}
	if !strings.Contains(rec.Header().Get("Access-Control-Allow-Methods"), "PATCH") {
		t.Errorf("Allow-Methods = %q, want it to include PATCH", rec.Header().Get("Access-Control-Allow-Methods"))
	}
}

func TestDevCORSAnswersThePreflightWithoutReachingTheHandler(t *testing.T) {
	rec := do(bareRouter(t, "development"), http.MethodOptions, "/v1/chats", map[string]string{
		"Origin":                        "http://localhost:5173",
		"Access-Control-Request-Method": "POST",
	})

	if rec.Code != http.StatusNoContent {
		t.Errorf("preflight status = %d, want 204", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("preflight body = %q, want empty", rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Max-Age") != "3600" {
		t.Errorf("Max-Age = %q, want 3600", rec.Header().Get("Access-Control-Max-Age"))
	}
}

func TestDevCORSIsInertInProduction(t *testing.T) {
	// Reflecting an arbitrary Origin with Allow-Credentials in production would
	// let any site read an authenticated user's data through the browser, so the
	// whole middleware is a no-op there. The request still has to reach the
	// handler: dropping it would turn a CORS mistake into an outage.
	rec := do(bareRouter(t, "production"), http.MethodGet, "/v1/me", map[string]string{
		"Origin": "https://evil.example",
	})

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Allow-Origin in production = %q, want it unset", got)
	}
	if rec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Error("Allow-Credentials set in production")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want the request to still reach requireAuth (401)", rec.Code)
	}
}

func TestDevCORSAddsNoHeadersWithoutAnOrigin(t *testing.T) {
	// Same-origin traffic and the desktop client send no Origin. Echoing one
	// back would be wrong, and a bare "*" with credentials is not a legal
	// combination for a credentialed request.
	rec := do(bareRouter(t, "development"), http.MethodGet, "/v1/me", nil)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS headers set for a request with no Origin")
	}
}

func TestStatusClassBuckets(t *testing.T) {
	for status, want := range map[int]string{
		200: "2xx", 204: "2xx", 299: "2xx",
		301: "3xx", 399: "3xx",
		400: "4xx", 401: "4xx", 404: "4xx", 429: "4xx", 499: "4xx",
		500: "5xx", 503: "5xx", 599: "5xx",
	} {
		if got := statusClass(status); got != want {
			t.Errorf("statusClass(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestAccessLogCountsTheResponseClass(t *testing.T) {
	// The metric is the only signal that a 5xx rate moved, so it has to be
	// attributed after the handler has run and with the final status.
	m := observability.NewMetrics()
	h := accessLog(m)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/chats", nil))

	served := httptest.NewRecorder()
	m.Handler().ServeHTTP(served, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	want := `bloom_http_requests_total{method="GET",route="v1",status="4xx"} 1`
	if !strings.Contains(served.Body.String(), want) {
		t.Errorf("/metrics missing %q", want)
	}
}

func TestBearerToken(t *testing.T) {
	// The scheme match is case-insensitive per RFC 7235, and an empty token
	// after the scheme counts as missing so requireAuth rejects it.
	for _, tc := range []struct {
		header string
		want   string
	}{
		{"Bearer abc123", "abc123"},
		{"bearer abc123", "abc123"},
		{"BEARER abc123", "abc123"},
		{"Bearer   spaced  ", "spaced"},
		{"Bearer", ""},
		{"Bearer ", ""},
		{"Basic abc123", ""},
		{"abc123", ""},
		{"", ""},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		if got := bearerToken(req); got != tc.want {
			t.Errorf("bearerToken(%q) = %q, want %q", tc.header, got, tc.want)
		}
	}
}

// ---- the route table -------------------------------------------------------

// authedRoutes is the set of endpoints registered inside the requireAuth group.
// It is written out rather than derived from the router so that a route moved
// out of the group — the one mistake that would silently expose it — shows up
// as a test failure instead of a passing walk.
var authedRoutes = []struct{ method, pattern string }{
	{http.MethodGet, "/v1/me"},
	{http.MethodPatch, "/v1/me"},
	{http.MethodGet, "/v1/permissions"},
	{http.MethodGet, "/v1/users/search"},
	{http.MethodGet, "/v1/users/contacts"},
	{http.MethodGet, "/v1/users/{id}"},
	{http.MethodGet, "/v1/auth/sessions"},
	{http.MethodPost, "/v1/auth/sessions/{id}/revoke"},
	{http.MethodPost, "/v1/auth/logout"},
	{http.MethodPost, "/v1/chats/direct"},
	{http.MethodPost, "/v1/chats/saved"},
	{http.MethodPost, "/v1/chats/group"},
	{http.MethodGet, "/v1/chats"},
	{http.MethodPost, "/v1/chats/{id}/pin"},
	{http.MethodPost, "/v1/chats/{id}/archive"},
	{http.MethodPost, "/v1/chats/{id}/mute"},
	{http.MethodDelete, "/v1/chats/{id}"},
	{http.MethodPatch, "/v1/chats/{id}"},
	{http.MethodPut, "/v1/chats/{id}/draft"},
	{http.MethodGet, "/v1/chats/{id}/info"},
	{http.MethodPost, "/v1/chats/{id}/members"},
	{http.MethodDelete, "/v1/chats/{id}/members/{userId}"},
	{http.MethodPost, "/v1/chats/{id}/members/{userId}/role"},
	{http.MethodPut, "/v1/chats/{id}/members/{userId}/permissions"},
	{http.MethodPost, "/v1/chats/{id}/members/{userId}/transfer"},
	{http.MethodPost, "/v1/chats/{id}/leave"},
	{http.MethodPost, "/v1/chats/{id}/invites"},
	{http.MethodGet, "/v1/chats/{id}/invites"},
	{http.MethodDelete, "/v1/chats/{id}/invites/{linkId}"},
	{http.MethodPost, "/v1/chats/{id}/join-requests"},
	{http.MethodPost, "/v1/chats/{id}/join-requests/{reqId}/decide"},
	{http.MethodPost, "/v1/chats/invites/redeem"},
	{http.MethodGet, "/v1/chats/{id}/messages"},
	{http.MethodGet, "/v1/chats/{id}/difference"},
	{http.MethodGet, "/v1/chats/{id}/search"},
	{http.MethodGet, "/v1/chats/{id}/pinned"},
	{http.MethodPost, "/v1/chats/{id}/messages/{messageId}/pin"},
	{http.MethodPost, "/v1/chats/{id}/messages/{messageId}/view"},
	{http.MethodPost, "/v1/chats/{id}/messages/{messageId}/replies"},
	{http.MethodGet, "/v1/chats/{id}/messages/{messageId}/replies"},
	{http.MethodPatch, "/v1/chats/{id}/discussions"},
	{http.MethodGet, "/v1/search/messages"},
	{http.MethodGet, "/v1/folders"},
	{http.MethodPost, "/v1/folders"},
	{http.MethodPut, "/v1/folders/order"},
	{http.MethodPatch, "/v1/folders/{id}"},
	{http.MethodDelete, "/v1/folders/{id}"},
	{http.MethodPost, "/v1/files"},
	{http.MethodGet, "/v1/files/{id}"},
	{http.MethodPatch, "/v1/files/{id}/thumbnail"},
	{http.MethodPost, "/v1/files/upload"},
	{http.MethodPut, "/v1/files/upload/{uploadId}/parts/{partNumber}"},
	{http.MethodPost, "/v1/files/upload/{uploadId}/complete"},
	{http.MethodDelete, "/v1/files/upload/{uploadId}"},
	{http.MethodPost, "/v1/push/subscribe"},
	{http.MethodPost, "/v1/push/unsubscribe"},
}

// publicRoutes must stay reachable without a bearer token: the login handshake
// has no session yet, and the health and metrics endpoints are scraped.
var publicRoutes = []struct{ method, pattern string }{
	{http.MethodGet, "/healthz"},
	{http.MethodGet, "/readyz"},
	{http.MethodGet, "/metrics"},
	{http.MethodPost, "/v1/auth/request-code"},
	{http.MethodPost, "/v1/auth/verify-code"},
	{http.MethodPost, "/v1/auth/refresh"},
	{http.MethodGet, "/v1/push/key"},
	{http.MethodGet, "/v1/ws"},
}

// concrete turns a chi pattern into a requestable path by substituting a value
// for every {param}.
func concrete(pattern string) string {
	parts := strings.Split(pattern, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, "{") {
			parts[i] = "test-value"
		}
	}
	return strings.Join(parts, "/")
}

func registeredRoutes(t *testing.T) map[string]bool {
	t.Helper()
	// NewRouter is declared to return http.Handler but always builds a
	// *chi.Mux; chi.Walk needs the concrete type to enumerate the tree.
	r, ok := bareRouter(t, "production").(*chi.Mux)
	if !ok {
		t.Fatalf("NewRouter returned %T, want *chi.Mux", bareRouter(t, "production"))
	}
	out := make(map[string]bool)
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		out[method+" "+route] = true
		return nil
	})
	if err != nil {
		t.Fatalf("chi.Walk: %v", err)
	}
	return out
}

func TestRouteTableMatchesTheDocumentedSurface(t *testing.T) {
	got := registeredRoutes(t)

	want := make(map[string]bool, len(authedRoutes)+len(publicRoutes))
	for _, r := range append(append([]struct{ method, pattern string }{}, authedRoutes...), publicRoutes...) {
		want[r.method+" "+r.pattern] = true
	}

	for route := range want {
		if !got[route] {
			t.Errorf("route %s is documented but not registered", route)
		}
	}
	for route := range got {
		if !want[route] {
			t.Errorf("route %s is registered but not in the documented surface", route)
		}
	}
	if len(want) != 64 {
		t.Errorf("documented surface has %d routes, want 64 — update this test when a route is added", len(want))
	}
}

func TestEveryAuthedRouteRejectsAnAnonymousCaller(t *testing.T) {
	// A route left outside the group would answer 500 here instead of 401,
	// because the handler's nil service dependencies panic into Recoverer. So
	// this doubles as a check that the group covers what the list says.
	h := bareRouter(t, "production")

	for _, route := range authedRoutes {
		t.Run(route.method+" "+route.pattern, func(t *testing.T) {
			rec := do(h, route.method, concrete(route.pattern), nil)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body: %s)", rec.Code, rec.Body.String())
			}
			var envelope struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("401 body is not the JSON error envelope: %v (%q)", err, rec.Body.String())
			}
			if envelope.Error != "missing bearer token" {
				t.Errorf("error = %q, want %q", envelope.Error, "missing bearer token")
			}
		})
	}
}

func TestANonBearerAuthorizationHeaderIsStillRejected(t *testing.T) {
	// A client sending the raw token with no scheme must not slip through, and
	// neither must a Basic-auth header.
	for _, header := range []string{"Basic dXNlcjpwYXNz", "abc123", "Token abc123"} {
		rec := do(bareRouter(t, "production"), http.MethodGet, "/v1/me", map[string]string{
			"Authorization": header,
		})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Authorization: %q gave status %d, want 401", header, rec.Code)
		}
	}
}

func TestUnknownRouteIsNotFound(t *testing.T) {
	rec := do(bareRouter(t, "production"), http.MethodGet, "/v1/nope", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestWrongMethodOnAKnownRouteIsNotFound(t *testing.T) {
	// chi answers 405 for a registered path with an unregistered method; either
	// way the client must not see a 2xx.
	rec := do(bareRouter(t, "production"), http.MethodDelete, "/v1/auth/request-code", nil)
	if rec.Code == http.StatusOK {
		t.Errorf("status = 200, want a rejection for an unregistered method")
	}
}

func TestWriteErrorEmitsAValidJSONEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	writeError(rec, http.StatusConflict, "chat already exists")

	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var envelope struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("body is not valid JSON: %v (%q)", err, rec.Body.String())
	}
	if envelope.Error != "chat already exists" {
		t.Errorf("error = %q", envelope.Error)
	}
}

func TestWriteErrorEscapesSoAMessageCannotBreakOutOfTheJSON(t *testing.T) {
	// The envelope is assembled by string concatenation rather than
	// json.Marshal, so the escaping is hand-written. A message carrying a quote
	// or a backslash is the one place that can produce a body the client's
	// JSON.parse rejects — turning a server-side detail into a confusing
	// client-side SyntaxError.
	//
	// The invariant asserted is the round trip: whatever goes in must come back
	// out of a real JSON decode, and no raw control character may reach the
	// wire.
	for _, message := range []string{
		`say "hi"`,
		`back\slash`,
		"line\nbreak",
		"tab\there",
		"cr\rreturn",
		`{"error":"forged"}`,
		`"}`,
		"",
		"unicode: héllo → 世界",
	} {
		rec := httptest.NewRecorder()
		writeError(rec, http.StatusBadRequest, message)

		var envelope struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Errorf("writeError(%q) produced unparseable JSON: %v (body %q)", message, err, rec.Body.String())
			continue
		}
		if envelope.Error != message {
			t.Errorf("writeError(%q) round-tripped to %q", message, envelope.Error)
		}
		// A raw newline or control byte inside the body would be legal JSON
		// only if escaped, so any unescaped one means the escaper missed a case.
		for _, b := range []byte(rec.Body.String()) {
			if b < 0x20 && b != '\n' {
				t.Errorf("writeError(%q) emitted raw control byte %#x in %q", message, b, rec.Body.String())
			}
		}
	}
}

func TestHandlerContextAccessors(t *testing.T) {
	// These read the values requireAuth injected. A miss returns the zero value
	// rather than panicking, so a handler reached without the gate degrades to
	// "anonymous" instead of crashing.
	h := &Handlers{}
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	if h.user(req) != nil {
		t.Error("user() without a context value, want nil")
	}
	if h.userID(req) != "" {
		t.Error("userID() without a context value, want empty")
	}
	if h.sessionID(req) != "" {
		t.Error("sessionID() without a context value, want empty")
	}

	ctx := context.WithValue(req.Context(), ctxSessionID{}, "sess-1")
	if got := h.sessionID(req.WithContext(ctx)); got != "sess-1" {
		t.Errorf("sessionID() = %q, want sess-1", got)
	}
}
