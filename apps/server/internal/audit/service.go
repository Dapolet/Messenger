package audit

import (
	"context"
	"log/slog"

	"bloom/server/internal/observability"
	"bloom/server/internal/store"
)

// Entry is one event to append to the log.
type Entry struct {
	// Actor is who did it. Empty for an unauthenticated event -- a failed code
	// verification, a code request against a destination nobody has claimed yet.
	Actor string
	// Session ties the event to the request's session, so "which device revoked
	// this" is answerable. Empty where there is no session.
	Session string
	Action  Action
	// TargetKind / TargetID are the subject. Both are optional.
	TargetKind TargetKind
	TargetID   string
	// Detail is free-form structured context. It must never carry a credential:
	// an invite token, a refresh token or an OTP code would land in a table that
	// is read far more widely than the request log.
	Detail map[string]any
	// IP is the effective client address as resolved by config.ClientIP.
	IP string
}

// Recorder is the write side, narrowed to the one method a mutating package
// needs. Depending on this rather than on *Service is what lets chats, messages,
// users and push record events without importing anything that knows about
// queries, metrics or the admin gate -- and without a package that only appends
// a row having to grow a dependency it would otherwise never use.
type Recorder interface {
	Record(ctx context.Context, e Entry)
}

// Service appends events and, with the same database handle, reads them back.
//
// It is constructed once per process and handed to the mutating services as a
// Recorder. cmd/api also keeps the concrete type, because the read endpoint needs
// List.
type Service struct {
	db      *store.DB
	metrics *observability.Metrics
}

// New builds the audit service. A nil metrics is tolerated so a caller that only
// wants the write path does not have to construct a registry it will never read.
func New(db *store.DB, metrics *observability.Metrics) *Service {
	return &Service{db: db, metrics: metrics}
}

// Record appends one event.
//
// It never returns an error and never blocks the caller: a failure to write the
// log must not fail the mutation the log describes, or a full disk would take
// chat down. The cost of that choice is that a dropped event is invisible to the
// caller, so both the write failure and an action outside the closed set are
// counted (AuditWriteFailures / AuditUnknownActions) and logged. An audit trail
// that silently loses rows is the failure mode this package has to avoid, and
// "we wrote it" as a return value is not something a mutation should be branching
// on anyway.
func (s *Service) Record(ctx context.Context, e Entry) {
	// A nil receiver is checked rather than assumed away, because this method is
	// reached through the Recorder interface and a *Service is what main holds: a
	// caller that stored a nil *audit.Service in that interface has a non-nil
	// interface value, so the package-level nil check in Record cannot see it.
	// Without this, the panic would land on the success path of a mutation.
	if s == nil || s.db == nil {
		return
	}
	if !e.Action.IsKnown() {
		// The row still gets written -- a log that drops the event because its
		// name is misspelled is losing exactly the row someone would come to
		// read -- but the metric label is withheld, because that is the thing
		// that is unbounded.
		s.count(func(m *observability.Metrics) { m.AuditUnknownActions.Inc() })
		slog.Warn("audit: action outside the declared set",
			"action", string(e.Action))
	}
	if err := s.db.InsertAudit(ctx, store.AuditEntry{
		ActorID:    e.Actor,
		SessionID:  e.Session,
		Action:     string(e.Action),
		TargetKind: string(e.TargetKind),
		TargetID:   e.TargetID,
		Detail:     e.Detail,
		IP:         e.IP,
	}); err != nil {
		s.count(func(m *observability.Metrics) { m.AuditWriteFailures.Inc() })
		slog.Warn("audit: write failed",
			"action", string(e.Action), "actor", e.Actor, "error", err)
		return
	}
	if e.Action.IsKnown() {
		s.count(func(m *observability.Metrics) { m.AuditEvents.WithLabelValues(string(e.Action)).Inc() })
	}
}

// Record is the nil-tolerant call sites use. A consumer that was never wired with
// a service -- a test, or a graph assembled by hand -- drops the event instead of
// panicking inside the success path of a mutation.
func Record(ctx context.Context, r Recorder, e Entry) {
	if r == nil {
		return
	}
	r.Record(ctx, e)
}

// count runs f against the metrics if there are any.
func (s *Service) count(f func(*observability.Metrics)) {
	if s == nil || s.metrics == nil {
		return
	}
	f(s.metrics)
}
