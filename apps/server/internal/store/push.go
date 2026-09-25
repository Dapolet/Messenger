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

type PushTarget struct {
	UserID      string
	DisplayName string
	MutedUntil  *time.Time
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

func (db *DB) PushTargetsForChat(ctx context.Context, chatID, excludeUserID string) ([]PushTarget, error) {
	rows, err := db.Pool.Query(ctx, `
		select cm.user_id, coalesce(nullif(u.display_name, ''), u.username), cm.muted_until
		from conversation_members cm
		join users u on u.id = cm.user_id
		where cm.conversation_id = $1::uuid and cm.user_id <> $2::uuid`, chatID, excludeUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushTarget
	for rows.Next() {
		var t PushTarget
		if err := rows.Scan(&t.UserID, &t.DisplayName, &t.MutedUntil); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
