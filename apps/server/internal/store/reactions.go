package store

import (
	"context"
)

// Reaction is one emoji summary row: how many distinct users reacted and
// whether the (optional) observer is one of them.
type Reaction struct {
	Emoji string
	Count int
	Mine  bool
}

// ReactionsForMessages returns, per message id, the aggregated emoji
// summaries (ascending by emoji) within one conversation. The observer's own
// reactions are flagged via bool_or. Empty messageIDs yields an empty map.
func (db *DB) ReactionsForMessages(ctx context.Context, chatID string, messageIDs []string, observer string) (map[string][]Reaction, error) {
	if len(messageIDs) == 0 {
		return map[string][]Reaction{}, nil
	}
	rows, err := db.Pool.Query(ctx, `
		select message_id::text, emoji, count(*)::int, bool_or(user_id = $2::uuid)
		from message_reactions
		where chat_id = $1::uuid and message_id = any($3::uuid[])
		group by message_id, emoji
		order by emoji`, chatID, observer, messageIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]Reaction)
	for rows.Next() {
		var msgID, emoji string
		var count int
		var mine bool
		if err := rows.Scan(&msgID, &emoji, &count, &mine); err != nil {
			return nil, err
		}
		out[msgID] = append(out[msgID], Reaction{Emoji: emoji, Count: count, Mine: mine})
	}
	return out, rows.Err()
}

// ReactionsForMessage is the single-message variant used by edit/ack paths.
func (db *DB) ReactionsForMessage(ctx context.Context, chatID, messageID, observer string) ([]Reaction, error) {
	rows, err := db.Pool.Query(ctx, `
		select emoji, count(*)::int, bool_or(user_id = $3::uuid)
		from message_reactions
		where chat_id = $1::uuid and message_id = $2::uuid
		group by emoji
		order by emoji`, chatID, messageID, observer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Reaction
	for rows.Next() {
		var emoji string
		var count int
		var mine bool
		if err := rows.Scan(&emoji, &count, &mine); err != nil {
			return nil, err
		}
		out = append(out, Reaction{Emoji: emoji, Count: count, Mine: mine})
	}
	return out, rows.Err()
}

// SetReaction replaces the caller's reaction on a message with emoji, in a
// single statement so remove+insert cannot be interleaved. Only a different
// held emoji is dropped (one reaction per user); re-setting the same emoji is
// a no-op that keeps the existing row.
func (db *DB) SetReaction(ctx context.Context, chatID, messageID, userID, emoji string) error {
	_, err := db.Pool.Exec(ctx, `
		with cleared as (
			delete from message_reactions
			where message_id = $1::uuid and user_id = $3::uuid and emoji <> $4
		)
		insert into message_reactions (message_id, chat_id, user_id, emoji)
		select $1::uuid, $2::uuid, $3::uuid, $4
		on conflict (message_id, user_id, emoji) do nothing`, messageID, chatID, userID, emoji)
	return err
}

// ClearReaction removes every reaction the caller holds on a message.
func (db *DB) ClearReaction(ctx context.Context, chatID, messageID, userID string) error {
	_, err := db.Pool.Exec(ctx, `
		delete from message_reactions
		where message_id = $1::uuid and user_id = $2::uuid`, messageID, userID)
	return err
}
