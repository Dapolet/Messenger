package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNewMetricsUsesAnIsolatedRegistry(t *testing.T) {
	// The integration and e2e harnesses each build their own *Metrics inside
	// the same process. With the default Prometheus registry the second call
	// would panic on duplicate collector registration, which would take a whole
	// suite down at TestMain rather than failing one test. Constructing twice
	// here is the regression guard for that.
	first := NewMetrics()
	second := NewMetrics()

	if first.registry == second.registry {
		t.Error("NewMetrics() returned a shared registry, want one per instance")
	}

	// Counters must be independent, not two handles onto the same series.
	first.AuthLogins.Inc()
	if got := counterValue(t, first, "bloom_auth_logins_total"); got != 1 {
		t.Errorf("first.AuthLogins = %v, want 1", got)
	}
	if got := counterValue(t, second, "bloom_auth_logins_total"); got != 0 {
		t.Errorf("second.AuthLogins = %v, want 0 — the two registries share state", got)
	}
}

// counterValue reads a single unlabelled counter out of a registry's text
// exposition, which keeps the assertion on the published series rather than on
// the Go handle.
func counterValue(t *testing.T, m *Metrics, name string) float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if !strings.HasPrefix(line, name+" ") {
			continue
		}
		var v float64
		for _, r := range strings.TrimPrefix(line, name+" ") {
			v = v*10 + float64(r-'0')
		}
		return v
	}
	return 0
}

func TestMetricsHandlerExposesTheNamedSeries(t *testing.T) {
	m := NewMetrics()
	m.WSConnections.Set(3)
	m.HTTPRequests.WithLabelValues("GET", "/v1/chats", "200").Inc()
	m.HTTPRequests.WithLabelValues("GET", "/v1/chats", "500").Inc()

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"bloom_ws_connections 3",
		`bloom_http_requests_total{method="GET",route="/v1/chats",status="200"} 1`,
		`bloom_http_requests_total{method="GET",route="/v1/chats",status="500"} 1`,
		// The Go/process collectors are registered too, so a scrape carries
		// runtime context alongside the app's own series.
		"go_goroutines",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics body missing %q", want)
		}
	}
}

func TestCheckerReportsReadyOnlyWhenEveryDependencyPasses(t *testing.T) {
	ok := func(context.Context) error { return nil }
	bad := func(context.Context) error { return errors.New("dial tcp 127.0.0.1:5432: connection refused") }

	tests := []struct {
		name       string
		checks     []func(context.Context) error
		wantStatus int
		wantBody   string
	}{
		{
			name:       "no dependencies at all is ready",
			checks:     nil,
			wantStatus: http.StatusOK,
			wantBody:   "ok",
		},
		{
			name:       "all dependencies healthy",
			checks:     []func(context.Context) error{ok, ok, ok},
			wantStatus: http.StatusOK,
			wantBody:   "ok",
		},
		{
			name:       "one failing dependency is not ready",
			checks:     []func(context.Context) error{ok, bad, ok},
			wantStatus: http.StatusServiceUnavailable,
			// The dependency's own error is surfaced verbatim: an operator
			// reading a 503 needs to know *which* downstream failed, not just
			// that readiness failed.
			wantBody: "not ready: dial tcp 127.0.0.1:5432: connection refused",
		},
		{
			name:       "the first dependency failing is enough",
			checks:     []func(context.Context) error{bad, bad},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   "not ready",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			NewChecker(tc.checks...).Handle(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

			if rec.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if got := rec.Body.String(); !strings.Contains(got, tc.wantBody) {
				t.Errorf("body = %q, want it to contain %q", got, tc.wantBody)
			}
		})
	}
}

func TestCheckerStopsAtTheFirstFailingDependency(t *testing.T) {
	// A readiness probe that keeps probing after a failure keeps paying the
	// timeout for every remaining dependency, so the orchestrator sees a slow
	// probe rather than a fast negative.
	secondRan := false
	c := NewChecker(
		func(context.Context) error { return errors.New("postgres down") },
		func(context.Context) error { secondRan = true; return nil },
	)

	rec := httptest.NewRecorder()
	c.Handle(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if secondRan {
		t.Error("a dependency after the failing one still ran, want short-circuit")
	}
}

func TestCheckerGivesEachDependencyADeadline(t *testing.T) {
	// Postgres and Redis pings both hang when the host is a black hole rather
	// than a closed port, so the two-second budget is what keeps a health check
	// from becoming the thing that hangs. A dependency that respects the context
	// is enough to observe it.
	c := NewChecker(func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Error("dependency context has no deadline")
			return nil
		}
		if remaining := time.Until(deadline); remaining <= 0 || remaining > 2*time.Second {
			t.Errorf("dependency budget = %v, want (0, 2s]", remaining)
		}
		return nil
	})

	rec := httptest.NewRecorder()
	c.Handle(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestCheckerReleasesTheRequestContextAfterHandling(t *testing.T) {
	// Handle wraps r.Context() in a 2s timeout and defers the cancel. Leaking it
	// would pin a timer per probe, which is a slow leak under a 1s scrape
	// interval: a vet-level mistake that no functional test would catch.
	outer, cancelOuter := context.WithCancel(context.Background())
	defer cancelOuter()

	seen := make(chan context.Context, 1)
	c := NewChecker(func(ctx context.Context) error {
		seen <- ctx
		return nil
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(outer)
	c.Handle(rec, req)

	inner := <-seen
	if inner == context.Background() {
		t.Fatal("dependency received the background context, want a derived one")
	}
	// The derived context must already be cancelled by the time Handle returns.
	select {
	case <-inner.Done():
	default:
		t.Error("dependency context was not cancelled after Handle returned")
	}
}
