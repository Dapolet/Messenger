package httpserver

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"bloom/server/internal/audit"
)

// auditList serves GET /v1/admin/audit, a newest-first page of the security event
// log.
//
// Access is an explicit allowlist of user ids (BLOOM_AUDIT_ADMINS) rather than a
// chat permission, for two reasons. The log describes every account's history
// rather than one conversation, so a per-chat permission has nothing to hang off;
// and "who may read this" should be a decision an operator makes about named
// people. An empty allowlist answers 403 to everyone, which is the direction to
// fail in: a misconfigured reader costs a phone call, and a misconfigured writer
// costs the evidence.
//
// The 403 is deliberately the same response for "not an admin" as for anything
// else, and it does not distinguish an empty allowlist from a non-empty one that
// simply does not contain the caller.
func (h *Handlers) auditList(w http.ResponseWriter, r *http.Request) {
	if !h.deps.Config.IsAuditAdmin(h.userID(r)) {
		writeError(w, http.StatusForbidden, "not permitted")
		return
	}
	q := r.URL.Query()

	action, err := audit.ParseAction(q.Get("action"))
	if err != nil {
		// An action the system does not declare can only ever match nothing, and
		// answering with an empty page would claim the filter was understood.
		writeError(w, http.StatusBadRequest, "unknown action")
		return
	}

	// actor_id is validated here rather than left to the database, because a
	// malformed uuid would otherwise surface as a 500 from a bad query parameter.
	actorID := strings.TrimSpace(q.Get("actor_id"))
	if actorID != "" {
		if _, err := uuid.Parse(actorID); err != nil {
			writeError(w, http.StatusBadRequest, "actor_id must be a user id")
			return
		}
	}
	targetID := strings.TrimSpace(q.Get("target_id"))
	if targetID != "" {
		if _, err := uuid.Parse(targetID); err != nil {
			writeError(w, http.StatusBadRequest, "target_id must be an id")
			return
		}
	}

	var since time.Time
	if v := strings.TrimSpace(q.Get("since")); v != "" {
		ts, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "since must be an RFC3339 timestamp")
			return
		}
		since = ts
	}
	beforeTS, err := intParam(r, "before_ts")
	if err != nil {
		writeError(w, http.StatusBadRequest, "before_ts must be unix milliseconds")
		return
	}
	beforeID, err := intParam(r, "before_id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "before_id must be a row id")
		return
	}
	// A cursor needs both halves. Accepting before_ts alone would re-serve the
	// rows written in that same millisecond, which looks like a pagination bug in
	// the client rather than in the request.
	if (beforeTS > 0) != (beforeID > 0) {
		writeError(w, http.StatusBadRequest, "before_ts and before_id must be sent together")
		return
	}
	page, err := h.deps.Audit.List(r.Context(), audit.Filter{
		ActorID:    actorID,
		Action:     action,
		TargetKind: audit.TargetKind(strings.TrimSpace(q.Get("target_kind"))),
		TargetID:   targetID,
		Since:      since,
		BeforeTS:   beforeTS,
		BeforeID:   beforeID,
		Limit:      parseLimit(r, 50),
	})
	if err != nil {
		if errors.Is(err, audit.ErrUnknownAction) {
			writeError(w, http.StatusBadRequest, "unknown action")
			return
		}
		slog.Warn("audit: list", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to read the audit log")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// intParam reads a non-negative int query parameter. An empty value is 0, not an
// error, so an optional cursor stays optional.
func intParam(r *http.Request, name string) (int64, error) {
	v := strings.TrimSpace(r.URL.Query().Get(name))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("not a non-negative integer")
	}
	return n, nil
}
