package store

import (
	"context"
	"time"
)

type PushSubscription struct {
	Endpoint string
	P256dh   string
	Auth     string
}

// PushTarget is one deliverable push subscription belonging to a member of the
// chat being notified. A user with several devices contributes several rows, so
// the caller does not re-read their subscriptions.
type PushTarget struct {
	UserID         string
	DisplayName    string
	MutedUntil     *time.Time
	NotifyDisabled bool
	Endpoint       string
	P256dh         string
	Auth           string
}

func (db *DB) UpsertPushSubscription(ctx context.Context, userID, endpoint, p256dh, authKey string) error {
	_, err := db.Pool.Exec(ctx, `
		insert into push_subscriptions (user_id, endpoint, p256dh, auth)
		values ($1::uuid, $2, $3, $4)
		on conflict (endpoint) do update
		set user_id = $1::uuid, p256dh = $3, auth = $4, updated_at = now()`,
		userID, endpoint, p256dh, authKey)
	return err
}

func (db *DB) DeletePushSubscription(ctx context.Context, userID, endpoint string) error {
	_, err := db.Pool.Exec(ctx, `
		delete from push_subscriptions where user_id = $1::uuid and endpoint = $2`, userID, endpoint)
	return err
}

func (db *DB) PushSubscriptionsForUser(ctx context.Context, userID string) ([]PushSubscription, error) {
	rows, err := db.Pool.Query(ctx, `
		select endpoint, p256dh, auth from push_subscriptions where user_id = $1::uuid`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushSubscription
	for rows.Next() {
		var s PushSubscription
		if err := rows.Scan(&s.Endpoint, &s.P256dh, &s.Auth); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// PushTargetsForChat returns the push subscriptions of every member of chatID
// except the sender, capped at limit subscriptions.
//
// Two properties matter at group scale:
//
//   - It joins push_subscriptions, so the working set is *subscriptions*, not
//     members. A 200k-member group where 2k people have push enabled costs 2k
//     rows, not 200k — the previous member-driven query loaded every member
//     into memory just to discover most of them were not deliverable.
//   - It reads notification_prefs.notify, the per-member channel notification
//     toggle, so a muted channel does not need a second filtering pass.
//
// Rows are ordered by read watermark descending as an engagement proxy, so when
// the cap truncates the set it drops the least-engaged members first. The
// caller asks for limit+1 and treats the overflow as a truncation signal, so
// truncation never needs a second counting query.
func (db *DB) PushTargetsForChat(ctx context.Context, chatID, excludeUserID string, limit int) ([]PushTarget, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.Pool.Query(ctx, `
		select cm.user_id::text,
		       coalesce(nullif(u.display_name, ''), u.username),
		       cm.muted_until,
		       coalesce((cm.notification_prefs->>'notify')::boolean, true),
		       ps.endpoint, ps.p256dh, ps.auth
		from conversation_members cm
		join users u on u.id = cm.user_id
		join push_subscriptions ps on ps.user_id = cm.user_id
		where cm.conversation_id = $1::uuid and cm.user_id <> $2::uuid
		order by cm.last_read_seq desc, cm.user_id
		limit $3`, chatID, excludeUserID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushTarget
	for rows.Next() {
		var t PushTarget
		if err := rows.Scan(&t.UserID, &t.DisplayName, &t.MutedUntil,
			&t.NotifyDisabled, &t.Endpoint, &t.P256dh, &t.Auth); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// MemberUserIDs returns every member of chatID. It is used for the bulk
// membership evictions a group deletion triggers, not for delivery: unlike
// PushTargetsForChat it walks all members, so it is only safe on paths that
// genuinely need the complete set.
func (db *DB) MemberUserIDs(ctx context.Context, chatID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`select user_id::text from conversation_members where conversation_id = $1::uuid`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
