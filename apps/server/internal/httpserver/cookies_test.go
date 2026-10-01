package httpserver

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"bloom/server/internal/config"
)

// proxyConfig trusts 10.0.0.0/8, which is the docker-compose network the
// one-box stack terminates TLS on. Everything else is untrusted, including the
// default httptest peer of 192.0.2.1.
func proxyConfig(trusted ...string) *config.Config {
	cfg := &config.Config{}
	for _, field := range trusted {
		p, err := netip.ParsePrefix(field)
		if err != nil {
			panic("bad test prefix " + field)
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, p)
	}
	return cfg
}

// The web build keeps the refresh token in this cookie instead of localStorage,
// so these attributes are the whole point of WS5: HttpOnly keeps the long-lived
// credential out of reach of injected script, SameSite cuts off cross-site
// CSRF carrying it, and Secure keeps it off a cleartext link.
func TestSetRefreshCookie(t *testing.T) {
	h := &Handlers{deps: &Deps{Config: proxyConfig()}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	h.setRefreshCookie(rec, req, "rotated-token", 24*time.Hour)

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != refreshCookieName {
		t.Errorf("cookie name = %q, want %q", c.Name, refreshCookieName)
	}
	if c.Value != "rotated-token" {
		t.Errorf("cookie value = %q, want rotated-token", c.Value)
	}
	if !c.HttpOnly {
		t.Error("cookie is not HttpOnly: injected script could read the refresh token")
	}
	if c.Path != "/" {
		t.Errorf("cookie path = %q, want /", c.Path)
	}
	if c.SameSite != http.SameSiteStrictMode {
		t.Errorf("SameSite = %v, want Strict so a cross-site form cannot ride the cookie", c.SameSite)
	}
	if c.MaxAge != int((24 * time.Hour).Seconds()) {
		t.Errorf("MaxAge = %d, want the refresh TTL in seconds", c.MaxAge)
	}
	if c.Secure {
		t.Error("cookie marked Secure on a plaintext request: the web build is served over http in dev")
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Cookie") {
		t.Errorf("Vary = %q, want it to include Cookie so shared caches split on credentials", got)
	}
}

func TestSetRefreshCookieSecureBehindTLSProxy(t *testing.T) {
	// SameSite Strict does not make a refresh endpoint safe to hit without the
	// cookie. Over HTTPS the cookie must travel only on TLS.
	h := &Handlers{deps: &Deps{Config: proxyConfig("10.0.0.0/8")}}
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	req.Header.Set("X-Forwarded-Proto", "HTTPS")
	req.RemoteAddr = "10.1.2.3:54321"
	rec := httptest.NewRecorder()
	h.setRefreshCookie(rec, req, "t", time.Hour)

	if c := rec.Result().Cookies()[0]; !c.Secure {
		t.Error("cookie not marked Secure despite X-Forwarded-Proto: https from a trusted proxy")
	}
}

// TestSetRefreshCookieInsecureFromUntrustedPeer is the reason isSecureRequest
// takes the config. Before it gated on the trusted-proxy list, anyone who could
// reach the origin directly could assert https in a header and be handed a
// Secure cookie on a plaintext connection -- which is a strictly worse outcome
// than omitting the flag, because the browser then refuses to send the cookie
// back over the working http path.
func TestSetRefreshCookieInsecureFromUntrustedPeer(t *testing.T) {
	h := &Handlers{deps: &Deps{Config: proxyConfig("10.0.0.0/8")}}
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.RemoteAddr = "203.0.113.9:54321" // outside the trusted range
	rec := httptest.NewRecorder()
	h.setRefreshCookie(rec, req, "t", time.Hour)

	if c := rec.Result().Cookies()[0]; c.Secure {
		t.Error("cookie marked Secure from an untrusted peer asserting X-Forwarded-Proto")
	}
}

// An empty trusted-proxy list is the documented fail-closed default, so the
// header must be ignored outright rather than believed.
func TestSetRefreshCookieIgnoresForwardedProtoWithNoTrustedProxies(t *testing.T) {
	h := &Handlers{deps: &Deps{Config: proxyConfig()}}
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.RemoteAddr = "10.1.2.3:54321" // would match, but nothing is trusted
	rec := httptest.NewRecorder()
	h.setRefreshCookie(rec, req, "t", time.Hour)

	if c := rec.Result().Cookies()[0]; c.Secure {
		t.Error("cookie marked Secure with no trusted proxies configured")
	}
}

func TestClearRefreshCookie(t *testing.T) {
	h := &Handlers{deps: &Deps{Config: proxyConfig()}}
	rec := httptest.NewRecorder()
	h.clearRefreshCookie(rec, httptest.NewRequest(http.MethodPost, "/v1/auth/logout", nil))

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Value != "" {
		t.Errorf("cookie value = %q, want empty", c.Value)
	}
	if c.MaxAge != -1 {
		t.Errorf("MaxAge = %d, want -1 so the browser drops the cookie", c.MaxAge)
	}
}

func TestIsSecureRequest(t *testing.T) {
	cfg := proxyConfig("10.0.0.0/8")

	plain := httptest.NewRequest(http.MethodGet, "/", nil)
	if isSecureRequest(cfg, plain) {
		t.Error("plaintext request reported secure")
	}

	// httptest requests have TLS == nil; a real TLS termination sets it. TLS on
	// the connection needs no proxy trust, because it is not a header.
	tlsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	if !isSecureRequest(cfg, tlsReq) {
		t.Error("TLS request reported insecure")
	}

	proxied := httptest.NewRequest(http.MethodGet, "/", nil)
	proxied.Header.Set("X-Forwarded-Proto", "https")
	proxied.RemoteAddr = "10.1.2.3:54321"
	if !isSecureRequest(cfg, proxied) {
		t.Error("X-Forwarded-Proto: https from a trusted proxy reported insecure")
	}

	forced := httptest.NewRequest(http.MethodGet, "/", nil)
	forced.Header.Set("X-Forwarded-Proto", "http")
	forced.RemoteAddr = "10.1.2.3:54321"
	if isSecureRequest(cfg, forced) {
		t.Error("X-Forwarded-Proto: http reported secure")
	}

	// The spoofing cases: same header, untrusted peer.
	untrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrusted.RemoteAddr = "203.0.113.9:54321"
	if isSecureRequest(cfg, untrusted) {
		t.Error("X-Forwarded-Proto believed from an untrusted peer")
	}

	// A RemoteAddr that is not host:port at all must not panic and must not
	// become trusted by failing to parse.
	garbage := httptest.NewRequest(http.MethodGet, "/", nil)
	garbage.Header.Set("X-Forwarded-Proto", "https")
	garbage.RemoteAddr = "not-an-address"
	if isSecureRequest(cfg, garbage) {
		t.Error("unparseable RemoteAddr was treated as a trusted proxy")
	}

	// A link-local peer arrives with a zone on a unix socket; comparing without
	// it is what keeps an otherwise-matching prefix from missing.
	zoned := httptest.NewRequest(http.MethodGet, "/", nil)
	zoned.Header.Set("X-Forwarded-Proto", "https")
	zoned.RemoteAddr = "[fe80::1%25eth0]:443"
	linkLocal := proxyConfig("fe80::/10")
	if !isSecureRequest(linkLocal, zoned) {
		t.Error("link-local trusted proxy with a zone was not recognised")
	}
}
