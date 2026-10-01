package httpserver

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The web build keeps its refresh token in this cookie instead of localStorage,
// so these attributes are the whole point of WS5: HttpOnly keeps the long-lived
// credential out of reach of injected script, SameSite cuts off cross-site
// CSRF carrying it, and Secure keeps it off a cleartext link.
func TestSetRefreshCookie(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	setRefreshCookie(rec, req, "rotated-token", 24*time.Hour)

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
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	req.Header.Set("X-Forwarded-Proto", "HTTPS")
	rec := httptest.NewRecorder()
	setRefreshCookie(rec, req, "t", time.Hour)

	if c := rec.Result().Cookies()[0]; !c.Secure {
		t.Error("cookie not marked Secure despite X-Forwarded-Proto: https")
	}
}

func TestClearRefreshCookie(t *testing.T) {
	rec := httptest.NewRecorder()
	clearRefreshCookie(rec, httptest.NewRequest(http.MethodPost, "/v1/auth/logout", nil))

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
	plain := httptest.NewRequest(http.MethodGet, "/", nil)
	if isSecureRequest(plain) {
		t.Error("plaintext request reported secure")
	}

	// httptest requests have TLS == nil; a real TLS termination sets it.
	tlsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	if !isSecureRequest(tlsReq) {
		t.Error("TLS request reported insecure")
	}

	proxied := httptest.NewRequest(http.MethodGet, "/", nil)
	proxied.Header.Set("X-Forwarded-Proto", "https")
	if !isSecureRequest(proxied) {
		t.Error("X-Forwarded-Proto: https reported insecure")
	}

	forced := httptest.NewRequest(http.MethodGet, "/", nil)
	forced.Header.Set("X-Forwarded-Proto", "http")
	if isSecureRequest(forced) {
		t.Error("X-Forwarded-Proto: http reported secure")
	}
}
