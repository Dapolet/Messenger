package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// PollVotes is one poll's aggregated totals. Mine is the option_id the
// observer holds (0 when none, or for anonymous polls).
type PollVotes struct {
	// ByOption maps option_id (1-based) -> distinct voter count. Only option
	// ids that received votes appear.
	ByOption map[uint32]int
	// Mine is the observer's option_id, 0 when they have not voted.
	Mine uint32
	// Total is the number of distinct voters (sum of ByOption, equal to
	// distinct user count because the primary key spans (message_id, user_id)).
	Total int
}

// UpsertPollVote casts, moves, or withdraws a voter's choice in a poll. One
// vote per user per poll is enforced by the primary key; voting on another
// option simply moves the row. optionID must be pre-validated by the caller.
func (db *DB) UpsertPollVote(ctx context.Context, chatID, messageID, userID string, optionID uint32) error {
	_, err := db.Pool.Exec(ctx, `
		insert into poll_votes (message_id, chat_id, user_id, option_id)
		values ($1::uuid, $2::uuid, $3::uuid, $4)
		on conflict (message_id, user_id) do update
		set option_id = excluded.option_id, voted_at = now()`,
		messageID, chatID, userID, optionID)
	return err
}

// ClearPollVote withdraws the voter's choice entirely.
func (db *DB) ClearPollVote(ctx context.Context, chatID, messageID, userID string) error {
	_, err := db.Pool.Exec(ctx, `
		delete from poll_votes
		where message_id = $1::uuid and user_id = $2::uuid`, messageID, userID)
	return err
}

// ClosePoll freezes a poll by stamping closed=true on the stored content jsonb
// path. Poll content is stored as the protojson-encoded MessageContent, so the
// poll document lives at {'poll','poll'}. Returns ErrNotFound when the message
// is not a poll row (the kind guard prunes cross-partition edits).
func (db *DB) ClosePoll(ctx context.Context, chatID, messageID string) error {
	tag, err := db.Pool.Exec(ctx, `
		update messages m set content = jsonb_set(m.content, '{poll,poll,closed}', 'true', true)
		where m.conversation_id = $1::uuid and m.id = $2::uuid
		  and m.kind = 'poll'`, chatID, messageID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

// PollVotesForMessages aggregates votes per message within one conversation
// and flags the observer's own option. Empty messageIDs yields an empty map.
func (db *DB) PollVotesForMessages(ctx context.Context, chatID string, messageIDs []string, observer string) (map[string]*PollVotes, error) {
	if len(messageIDs) == 0 {
		return map[string]*PollVotes{}, nil
	}
	rows, err := db.Pool.Query(ctx, `
		select message_id::text, option_id, count(*)::int, bool_or(user_id = $2::uuid)
		from poll_votes
		where chat_id = $1::uuid and message_id = any($3::uuid[])
		group by message_id, option_id`, chatID, observer, messageIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*PollVotes)
	for rows.Next() {
		var msgID string
		var optionID uint32
		var count int
		var mine bool
		if err := rows.Scan(&msgID, &optionID, &count, &mine); err != nil {
			return nil, err
		}
		v := out[msgID]
		if v == nil {
			v = &PollVotes{ByOption: map[uint32]int{}}
			out[msgID] = v
		}
		v.ByOption[optionID] = count
		v.Total += count
		if mine {
			v.Mine = optionID
		}
	}
	return out, rows.Err()
}
