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

	// BotUpdatesDropped counts bot updates discarded because the bot's queue
	// was already at its depth cap. Unlike a truncated push fan-out this loses
	// work outright: a dropped command is never retried, so a rising value means
	// a bot is not keeping up and its replies are silently incomplete. It is
	// the only signal that this is happening.
	BotUpdatesDropped prometheus.Counter
	// BotWebhookFailures counts webhook deliveries that did not return 2xx, or
	// could not be sent. A bot using a webhook instead of long-poll sees
	// nothing else when its ingress is down.
	BotWebhookFailures prometheus.Counter
	// BotCommandsDispatched counts updates handed to a bot, by transport.
	BotCommandsDispatched *prometheus.CounterVec

	// BotCommandsDropped counts commands discarded because the background
	// dispatch pool's queue was full. Non-zero means bots are falling behind
	// faster than they can be told, which is a capacity problem rather than a
	// bug — but it is also silent delivery loss, so it is worth a page.
	BotCommandsDropped prometheus.Counter

	// AuditEvents counts appended audit rows, labelled by action. The label set
	// is bounded by audit.AllActions because an unvalidated action would be an
	// unbounded label and one bug would make the metric permanently expensive;
	// an action outside the set still gets its row written but lands on
	// AuditUnknownActions instead.
	AuditEvents *prometheus.CounterVec
	// AuditWriteFailures counts audit rows the database refused. An audit write
	// is deliberately never allowed to fail the mutation it describes, so this
	// is the only signal that the log has a hole in it -- it should be zero, and
	// a non-zero value means events are being lost silently.
	AuditWriteFailures prometheus.Counter
	// AuditUnknownActions counts events recorded with an action outside
	// audit.AllActions. Unlabelled on purpose: the action itself is the
	// unbounded thing, and it is named in the warn log beside this counter.
	AuditUnknownActions prometheus.Counter

	// Throttled counts requests refused by a rate limiter, labelled by the
	// limiter's prefix (the operation being bounded) rather than by user or
	// route, so the label set stays bounded by the number of limiters.
	//
	// This is the signal that a send throttle is engaging. A non-zero value is
	// not necessarily an attack -- a user in a large chat legitimately outruns
	// the budget -- but a sustained rise is the only evidence the ceiling is
	// doing anything, since a limiter nobody hits and a limiter that is missing
	// look identical from the outside.
	Throttled *prometheus.CounterVec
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
	m.BotUpdatesDropped = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_bot_updates_dropped_total",
		Help: "Bot updates discarded at the per-bot queue depth cap",
	})
	m.BotWebhookFailures = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_bot_webhook_failures_total",
		Help: "Bot webhook deliveries that failed or returned non-2xx",
	})
	m.BotCommandsDispatched = promauto.With(reg).NewCounterVec(prometheus.CounterOpts{
		Name: "bloom_bot_commands_dispatched_total",
		Help: "Bot updates handed to a bot, by transport",
	}, []string{"transport"})
	m.BotCommandsDropped = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_bot_commands_dropped_total",
		Help: "Commands dropped because the bot dispatch pool's queue was full",
	})
	m.AuditEvents = promauto.With(reg).NewCounterVec(prometheus.CounterOpts{
		Name: "bloom_audit_events_total", Help: "Audit rows appended, by action",
	}, []string{"action"})
	m.AuditWriteFailures = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_audit_write_failures_total",
		Help: "Audit rows the database refused; non-zero means the log has gaps",
	})
	m.AuditUnknownActions = promauto.With(reg).NewCounter(prometheus.CounterOpts{
		Name: "bloom_audit_unknown_actions_total",
		Help: "Audit events recorded with an action outside the declared set",
	})
	m.Throttled = promauto.With(reg).NewCounterVec(prometheus.CounterOpts{
		Name: "bloom_throttled_total",
		Help: "Requests refused by a rate limiter, by operation",
	}, []string{"op"})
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
