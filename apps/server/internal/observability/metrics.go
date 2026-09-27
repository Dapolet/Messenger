// Package observability exposes Prometheus metrics and health endpoints for
// the API/gateway process.
package observability

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Metrics struct {
	registry *prometheus.Registry

	HTTPRequests *prometheus.CounterVec
	HTTPDuration *prometheus.HistogramVec

	WSConnections   prometheus.Gauge
	WSActiveUsers   prometheus.Gauge
	WSMessagesIn    prometheus.Counter
	WSMessagesOut   prometheus.Counter
	MessagesSent    prometheus.Counter
	MessagesDropped prometheus.Counter
	RealtimeFanout  prometheus.Counter
	PresenceChanges prometheus.Counter
	AuthLogins      prometheus.Counter
	AuthFailures    prometheus.Counter
	SessionRevokes  prometheus.Counter
	// PushTruncated counts notifications whose recipient set exceeded the
	// fan-out cap and was truncated. Recipients beyond the cap still recover
	// the message on reconnect, but a rising value means push latency is being
	// traded for throughput in very large chats.
	PushTruncated prometheus.Counter
}

// NewMetrics registers process and custom metrics in an isolated registry.
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	reg.MustRegister(prometheus.NewGoCollector())

	m := &Metrics{registry: reg}
	m.HTTPRequests = promauto.With(reg).NewCounterVec(prometheus.CounterOpts{
		Name: "bloom_http_requests_total",
		Help: "HTTP requests by route and status class",
	}, []string{"method", "route", "status"})
	m.HTTPDuration = promauto.With(reg).NewHistogramVec(prometheus.HistogramOpts{
		Name:    "bloom_http_request_duration_seconds",
		Help:    "HTTP request latency",
		Buckets: prometheus.DefBuckets,
	}, []string{"method", "route"})
	m.WSConnections = promauto.With(reg).NewGauge(prometheus.GaugeOpts{
		Name: "bloom_ws_connections", Help: "Active websocket connections on this node",
	})
	m.WSActiveUsers = promauto.With(reg).NewGauge(prometheus.GaugeOpts{
		Name: "bloom_ws_active_users", Help: "Distinct authenticated users with an open socket on this node",
	})
	m.WSMessagesIn = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_ws_messages_in_total", Help: "Client envelopes received",
	})
	m.WSMessagesOut = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_ws_messages_out_total", Help: "Server envelopes sent",
	})
	m.MessagesSent = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_messages_sent_total", Help: "Messages persisted via the realtime path",
	})
	m.MessagesDropped = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_messages_dropped_total", Help: "Publish operations that failed to enqueue",
	})
	m.RealtimeFanout = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_realtime_fanout_total", Help: "Events published to Redis for fan-out",
	})
	m.PresenceChanges = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_presence_changes_total", Help: "Online/offline transitions recorded",
	})
	m.AuthLogins = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_auth_logins_total", Help: "Successful logins and token refreshes",
	})
	m.AuthFailures = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_auth_failures_total", Help: "Failed code verifications and token refreshes",
	})
	m.SessionRevokes = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_session_revokes_total", Help: "Sessions revoked (remote logout)",
	})
	m.PushTruncated = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_push_fanout_truncated_total",
		Help: "Push notifications truncated at the per-chat fan-out cap",
	})
	return m
}

func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// Checker reports readiness/liveness of downstream dependencies.
type Checker struct {
	checks []func(ctx context.Context) error
}

func NewChecker(checks ...func(ctx context.Context) error) *Checker {
	return &Checker{checks: checks}
}

// Handle serves GET /healthz|/readyz with 200 when all checks pass.
func (c *Checker) Handle(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	for _, check := range c.checks {
		if err := check(ctx); err != nil {
			slog.Warn("health check failed", "error", err)
			http.Error(w, "not ready: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
