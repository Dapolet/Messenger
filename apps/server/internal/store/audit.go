package store

import (
	"context"
	"encoding/json"
)

// AuditEntry is a session/security-sensitive event for the audit log.
type AuditEntry struct {
	ActorID   string
	SessionID string
	Action    string
	Detail    map[string]any
	IP        string
}

func (db *DB) InsertAudit(ctx context.Context, a AuditEntry) error {
	detail, _ := json.Marshal(a.Detail)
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
	_, err := db.Pool.Exec(ctx, `
		insert into audit_log (actor_id, session_id, action, detail, ip)
		values ($1::uuid, $2::uuid, $3, $4::jsonb, $5::inet)`,
		actorID, sessionID, a.Action, detail, ip)
	return err
}
