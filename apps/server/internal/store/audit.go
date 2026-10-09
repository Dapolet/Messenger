package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditEntry is a session/security-sensitive event for the audit log.
type AuditEntry struct {
	ActorID   string
	SessionID string
	Action    string
	// TargetKind / TargetID are the subject of the event -- the chat a member was
	// removed from, the member whose permissions changed. Added in 0020; both are
	// optional because plenty of events (a login, a failed code) have no subject
	// in the database at all.
	TargetKind string
	TargetID   string
	Detail     map[string]any
	IP         string
}

func (db *DB) InsertAudit(ctx context.Context, a AuditEntry) error {
	detail, _ := json.Marshal(a.Detail)
	// Every optional column goes through the same nil dance: they are typed (uuid,
	// inet) and a blank string would be a cast error rather than a NULL.
	var actorID, sessionID, ip any = a.ActorID, a.SessionID, a.IP
	if a.ActorID == "" {
		actorID = nil
	}
	if a.SessionID == "" {
		sessionID = nil
	}
	if a.IP == "" {
		ip = nil
	}
	var targetKind, targetID any = a.TargetKind, a.TargetID
	if a.TargetKind == "" {
		targetKind = nil
	}
	if a.TargetID == "" {
		targetID = nil
	}
	_, err := db.Pool.Exec(ctx, `
		insert into audit_log (actor_id, session_id, action, target_kind, target_id, detail, ip)
		values ($1::uuid, $2::uuid, $3, $4, $5, $6::jsonb, $7::inet)`,
		actorID, sessionID, a.Action, targetKind, targetID, detail, ip)
	return err
}

// AuditRow is one row of the audit log as stored.
type AuditRow struct {
	ID         int64
	ActorID    string
	SessionID  string
	Action     string
	TargetKind string
	TargetID   string
	Detail     map[string]any
	IP         string
	CreatedAt  time.Time
}

// AuditFilter narrows an audit-log read. The zero value means "everything,
// newest first", which is the right default for an operator opening the log.
//
// The zero value deliberately does not filter on time: an audit view that
// silently hid history would be worse than one that returns too much.
type AuditFilter struct {
	// ActorID restricts to one actor. It is cast to uuid in SQL, so a malformed
	// id is a database error; the handler validates it first and answers 400.
	ActorID string
	// Action is an exact match. Empty means any action.
	Action string
	// TargetKind / TargetID filter on the subject. An empty TargetID ignores
	// TargetKind rather than matching rows that have a kind and no id, so
	// "anything about chats" is expressible without a second field.
	TargetKind string
	TargetID   string
	// SinceMS is an inclusive lower bound on created_at in unix milliseconds.
	// Zero means no bound.
	SinceMS int64
	// BeforeTS / BeforeID are the opaque (created_at, id) cursor for the next
	// page, in the same units as SinceMS. BeforeID breaks ties between rows
	// written inside the same millisecond, which is routine under load.
	BeforeTS int64
	BeforeID int64
	// Limit is the page size. ListAudit clamps it; zero asks for the default.
	Limit int
}

// DefaultAuditLimit and MaxAuditLimit bound a page. The cap is generous because
// an export is the reason the endpoint exists, but it is a cap: a filter that
// combines actor with target is not served by a single index, so a caller asking
// for a million rows is asking the server to do it.
const (
	DefaultAuditLimit = 50
	MaxAuditLimit     = 500
)

const auditColumns = `id, coalesce(actor_id::text, ''), coalesce(session_id::text, ''),
	action, coalesce(target_kind, ''), coalesce(target_id, ''), detail,
	coalesce(host(ip), ''), created_at`

// ListAudit returns audit rows newest first, filtered by f.
//
// The ordering is (created_at desc, id desc) rather than id alone so that it is
// stable under backdated writes -- an import or a clock step must not make a row
// appear on two pages or on none -- and so that the cursor is unique, which a
// created_at-only comparison would not be at millisecond resolution.
func (db *DB) ListAudit(ctx context.Context, f AuditFilter) ([]AuditRow, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = DefaultAuditLimit
	}
	if limit > MaxAuditLimit {
		limit = MaxAuditLimit
	}

	var (
		sql  = `select ` + auditColumns + ` from audit_log where true`
		args []any
	)
	// bind appends one argument and returns its placeholder, so the filters below
	// read as the condition they express rather than as placeholder arithmetic.
	bind := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}

	if f.ActorID != "" {
		sql += " and actor_id = " + bind(f.ActorID) + "::uuid"
	}
	if f.Action != "" {
		sql += " and action = " + bind(f.Action)
	}
	// The two target filters are independent rather than a switch on the pair.
	// Keying them together would mean that asking for target_id alone -- which
	// is the more precise of the two questions, and the one the endpoint accepts
	// on its own -- matches nothing and returns every row instead, which is the
	// most dangerous way to be wrong about a filter.
	if f.TargetKind != "" {
		sql += " and target_kind = " + bind(f.TargetKind)
	}
	if f.TargetID != "" {
		sql += " and target_id = " + bind(f.TargetID)
	}
	if f.SinceMS > 0 {
		sql += " and created_at >= " + bind(time.UnixMilli(f.SinceMS)) + "::timestamptz"
	}
	// The cursor is compared as a row value, so BeforeID breaks ties that
	// BeforeTS cannot at millisecond resolution. Callers are expected to send both
	// halves: this function cannot tell "BeforeID unset" from "BeforeID is 0", and
	// a cursor with a zero id would match no rows rather than the page the caller
	// meant. audit.Service.List rejects the half-cursor so no caller reaches here
	// with one.
	if f.BeforeTS > 0 {
		// The id half of the cursor is inlined: it is an int64 this package
		// formatted itself, and binding it would make Postgres plan a generic
		// statement it cannot use the cursor scan for.
		sql += " and (created_at, id) < (" + bind(time.UnixMilli(f.BeforeTS)) +
			"::timestamptz, " + strconv.FormatInt(f.BeforeID, 10) + ")"
	}
	// Likewise inlined: limit is clamped above, so it is a number this package
	// chose, not one a caller supplied.
	sql += " order by created_at desc, id desc limit " + strconv.Itoa(limit)

	rows, err := db.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditRow, 0, limit)
	for rows.Next() {
		r, err := scanAuditRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func scanAuditRow(row pgx.Row) (*AuditRow, error) {
	var r AuditRow
	var detail []byte
	if err := row.Scan(&r.ID, &r.ActorID, &r.SessionID, &r.Action, &r.TargetKind,
		&r.TargetID, &detail, &r.IP, &r.CreatedAt); err != nil {
		return nil, err
	}
	// detail is NOT NULL with a {} default. A row that is not a JSON object
	// should cost that one row, not the whole page.
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &r.Detail); err != nil {
			return nil, err
		}
	}
	if r.Detail == nil {
		r.Detail = map[string]any{}
	}
	return &r, nil
}
