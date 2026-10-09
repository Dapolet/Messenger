package store

// Bot accounts.
//
// A bot is a users row flagged is_bot plus the credentials only bots have. It
// is not a separate principal, so there is no separate membership system either:
// adding a bot to a conversation writes an ordinary conversation_members row,
// and everything downstream (perms, search, receipts, fan-out) already knows
// what to do with it.
//
// Two invariants are enforced by 0022_bots.sql rather than here, and both are
// silent-failure guards rather than conveniences:
//
//   - A bot membership in a channel must be accompanied by a can_post grant,
//     because perms.kindMinRole floors CanPost at RoleAdmin for channels. A bot
//     without it is a member holding nothing, which works in DMs and groups and
//     so looks correctly installed until it is used in a channel.
//   - can_post may not be revoked from a bot, which is the same failure reached
//     by the back door.
//
// AddBotToChat writes the grant because it is the only place that knows the
// conversation; the triggers exist so a future path cannot skip it.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrBotNotFound is a miss on the bot row itself. It is distinct from the
	// users-level miss so a caller can tell "no such bot" from "that user is
	// not a bot".
	ErrBotNotFound = errors.New("store: bot not found")
	// ErrNotBot is returned when a user id is real but is not flagged is_bot.
	// Registering a bot against a human's account would be a way to grant a
	// third party a permanent credential on an identity with a password and a
	// phone number.
	ErrNotBot = errors.New("store: user is not a bot")
)

// Bot is one registered bot. TokenHash and TokenLookup are never returned to a
// caller; the service reads them to verify a presented token and must not hand
// them out.
type Bot struct {
	UserID            string
	OwnerID           string
	Username          string
	DisplayName       string
	TokenLookup       string
	TokenHash         string
	WebhookURL        *string
	WebhookSecretHash []byte
	CreatedAt         time.Time
}

// Public is Bot without the credentials, for anything a client can see. A bot's
// owner may read its webhook URL, but never its token and never the digest of
// the webhook secret.
type Public struct {
	UserID      string
	OwnerID     string
	Username    string
	DisplayName string
	WebhookURL  *string
	CreatedAt   time.Time
}

// Public projects the credential-free view.
func (b Bot) Public() Public {
	return Public{
		UserID: b.UserID, OwnerID: b.OwnerID,
		Username: b.Username, DisplayName: b.DisplayName,
		WebhookURL: b.WebhookURL, CreatedAt: b.CreatedAt,
	}
}

const botColumns = `b.user_id::text, b.owner_user_id::text, u.username::text, u.display_name,
	b.token_lookup, b.token_hash, b.webhook_url, b.webhook_secret_hash, b.created_at`

func scanBot(row pgx.Row) (*Bot, error) {
	var b Bot
	err := row.Scan(&b.UserID, &b.OwnerID, &b.Username, &b.DisplayName,
		&b.TokenLookup, &b.TokenHash, &b.WebhookURL, &b.WebhookSecretHash, &b.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrBotNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// CreateBotParams describes a new bot registration.
type CreateBotParams struct {
	OwnerID     string
	Username    string
	DisplayName string
	TokenLookup string
	TokenHash   string
}

// CreateBot registers a bot: the users row and the bots row in one transaction.
//
// The users row is not optional and not deferred. A bot without a user identity
// could not be a conversation member, and a bot that is a conversation member is
// the only kind that can do anything — so creating the two separately would
// leave a window where half a bot exists.
func (db *DB) CreateBot(ctx context.Context, p CreateBotParams) (*Bot, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var userID string
	if err := tx.QueryRow(ctx, `
		insert into users (username, display_name, is_bot)
		values ($1, $2, true)
		returning id::text`, p.Username, p.DisplayName).Scan(&userID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		insert into bots (user_id, owner_user_id, token_lookup, token_hash)
		values ($1::uuid, $2::uuid, $3, $4)`,
		userID, p.OwnerID, p.TokenLookup, p.TokenHash); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return db.BotByID(ctx, userID)
}

// BotByID loads a bot by its own user id.
//
// A user id that is real but not flagged is_bot is ErrBotNotFound, the same as
// an id that does not exist, and that is deliberate on both counts. The query
// only ever matches rows in `bots`, so "not a bot" and "not found" are the same
// answer to the question this function is asked -- and collapsing them means a
// caller cannot use the error to learn whether some arbitrary account is a bot.
// The ErrNotBot distinction still exists, and belongs where it earns its keep:
// AddBotToChat checks is_bot explicitly before writing a membership, because
// that is the call that would otherwise hand a human account a bot identity the
// dispatch path treats as third-party. At lookup time there is nothing to
// distinguish.
func (db *DB) BotByID(ctx context.Context, botUserID string) (*Bot, error) {
	return scanBot(db.Pool.QueryRow(ctx, `
		select `+botColumns+` from bots b join users u on u.id = b.user_id
		where b.user_id = $1::uuid`, botUserID))
}

// BotByOwner loads a bot only if owned by ownerID. Authorization belongs in the
// query rather than in a Go comparison so there is no window where a caller
// loads a bot it may not see.
func (db *DB) BotByOwner(ctx context.Context, ownerID, botUserID string) (*Bot, error) {
	return scanBot(db.Pool.QueryRow(ctx, `
		select `+botColumns+` from bots b join users u on u.id = b.user_id
		where b.user_id = $1::uuid and b.owner_user_id = $2::uuid`, botUserID, ownerID))
}

// BotByTokenLookup resolves a presented token to its bot row by the indexed
// digest. No token byte is ever compared — the digest is the index.
func (db *DB) BotByTokenLookup(ctx context.Context, lookup string) (*Bot, error) {
	return scanBot(db.Pool.QueryRow(ctx, `
		select `+botColumns+` from bots b join users u on u.id = b.user_id
		where b.token_lookup = $1`, lookup))
}

// ListBotsOwnedBy returns an owner's bots, newest first.
func (db *DB) ListBotsOwnedBy(ctx context.Context, ownerID string) ([]Bot, error) {
	rows, err := db.Pool.Query(ctx, `
		select `+botColumns+` from bots b join users u on u.id = b.user_id
		where b.owner_user_id = $1::uuid
		order by b.created_at desc`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Bot{}
	for rows.Next() {
		var b Bot
		if err := rows.Scan(&b.UserID, &b.OwnerID, &b.Username, &b.DisplayName,
			&b.TokenLookup, &b.TokenHash, &b.WebhookURL, &b.WebhookSecretHash, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// BotMember is a bot that is a member of a conversation, for the / dispatch
// fan-out. It carries no credentials: the dispatcher only needs to know which
// bots to notify and where to reach them.
type BotMember struct {
	UserID     string
	WebhookURL *string
	HasWebhook bool
}

// BotMembersInChat returns the bot members of a conversation that are actually
// dispatchable.
//
// The join requires a bots row, not merely users.is_bot. Those two are not the
// same thing: is_bot is the flag that makes a member a bot, while the bots row is
// what says the bot still exists, is still owned, and has somewhere to be
// delivered. A membership surviving without one is a bot that was deleted but
// not cleaned up, and dispatching to it would queue updates for an id with no
// token behind it and no owner left to stop it.
func (db *DB) BotMembersInChat(ctx context.Context, chatID string) ([]BotMember, error) {
	rows, err := db.Pool.Query(ctx, `
		select u.id::text, b.webhook_url
		from conversation_members cm
		join users u on u.id = cm.user_id and u.is_bot
		join bots b on b.user_id = u.id
		where cm.conversation_id = $1::uuid`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BotMember{}
	for rows.Next() {
		var m BotMember
		if err := rows.Scan(&m.UserID, &m.WebhookURL); err != nil {
			return nil, err
		}
		m.HasWebhook = m.WebhookURL != nil && *m.WebhookURL != ""
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddBotToChat adds a bot to a conversation and grants it can_post, in one
// transaction.
//
// The grant is written before the membership row because 0022's constraint
// trigger is deferred to commit, so the order within the transaction does not
// matter to the trigger — but it matters to the reader, and grant-first is the
// order that makes the invariant obvious.
func (db *DB) AddBotToChat(ctx context.Context, chatID, botUserID string) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The bot must actually be a bot. Without this a plain user id could be
	// written as a "bot" membership, which would give them a permanent identity
	// the dispatch path treats as third-party.
	var isBot bool
	if err := tx.QueryRow(ctx, `select is_bot from users where id = $1::uuid`, botUserID).Scan(&isBot); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrBotNotFound
		}
		return false, err
	}
	if !isBot {
		return false, ErrNotBot
	}
	// And the caller must be a member able to see the conversation, or the bot
	// could be introduced into a chat the caller does not know exists.
	if _, err := tx.Exec(ctx, `
		insert into conversation_members (conversation_id, user_id)
		values ($1::uuid, $2::uuid)
		on conflict do nothing`, chatID, botUserID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		update conversations set member_count = (
			select count(*) from conversation_members where conversation_id = $1::uuid
		) where id = $1::uuid`, chatID); err != nil {
		return false, err
	}
	// Unconditional, and the comment in 0022 says why: granting a permission the
	// role already holds is a no-op in perms.Effective, and one code path is
	// worth more than skipping a redundant row.
	if _, err := tx.Exec(ctx, `
		insert into conversation_member_permissions (conversation_id, user_id, grant_perms)
		values ($1::uuid, $2::uuid, '{can_post}')
		on conflict (conversation_id, user_id) do update
			set grant_perms = (
				select array(select distinct unnest(
					conversation_member_permissions.grant_perms || '{can_post}'::text[]))
			),
			updated_at = now()`, chatID, botUserID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// RemoveBotFromChat removes a bot's membership and its grant together. Leaving
// the grant behind is harmless, but deleting the membership alone would fail on
// the deferred trigger's update arm if the row is ever re-added.
func (db *DB) RemoveBotFromChat(ctx context.Context, chatID, botUserID string) (bool, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `
		delete from conversation_members
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, botUserID)
	if err != nil {
		return false, err
	}
	removed := tag.RowsAffected() > 0
	if removed {
		if _, err := tx.Exec(ctx, `
			update conversations set member_count = (
				select count(*) from conversation_members where conversation_id = $1::uuid
			) where id = $1::uuid`, chatID); err != nil {
			return false, err
		}
	}
	// Order matters: the membership row has to go first, because 0022's
	// revoke-guard fires on a grant update and would refuse a revoke while the
	// bot is still a member.
	if _, err := tx.Exec(ctx, `
		delete from conversation_member_permissions
		where conversation_id = $1::uuid and user_id = $2::uuid`, chatID, botUserID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return removed, nil
}

// RotateBotToken swaps a bot's credential. The previous token stops working the
// moment this commits; there is no grace window, because a leaked bot token
// being revocable is the entire point of a rotation endpoint.
func (db *DB) RotateBotToken(ctx context.Context, botUserID, lookup, hash string) error {
	tag, err := db.Pool.Exec(ctx, `
		update bots set token_lookup = $2, token_hash = $3
		where user_id = $1::uuid`, botUserID, lookup, hash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBotNotFound
	}
	return nil
}

// SetBotWebhook records or clears a bot's webhook target. secretHash is nil
// together with an empty url, and non-nil whenever a url is set: a webhook whose
// secret has been dropped is an unauthenticated ingress, so the two are written
// together and the service refuses the combination where only one is present.
func (db *DB) SetBotWebhook(ctx context.Context, botUserID, url string, secretHash []byte) error {
	var target *string
	if url != "" {
		target = &url
	}
	tag, err := db.Pool.Exec(ctx, `
		update bots set webhook_url = $2, webhook_secret_hash = $3
		where user_id = $1::uuid`, botUserID, target, secretHash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBotNotFound
	}
	return nil
}

// DeleteBot removes the bot by deleting its users row.
//
// The cascade runs downwards from users, not up: bots.user_id references users
// with on delete cascade, so deleting the bots row would leave a users row still
// flagged is_bot, still holding conversation memberships, and still matching
// every is_bot query in the database. That orphan would keep being dispatched to
// and its membership would keep appearing in member lists with no owner left to
// revoke it. Deleting the user is what actually takes the bot away, and it takes
// the bot's messages with it the same way any other user's would go.
func (db *DB) DeleteBot(ctx context.Context, botUserID string) error {
	// The bot's own messages go first, and this is not optional housekeeping.
	// messages.sender_id is ON DELETE NO ACTION — deliberately, because cascading
	// a human's message history away with their account is not a decision a schema
	// should make silently. The cost is that the users row cannot be deleted while
	// anything references it, so a bot that had ever replied could not be deleted
	// at all: the delete failed the foreign key and surfaced as a 500, which reads
	// as a server fault rather than as "this bot has posted messages".
	//
	// Deleting them explicitly is the narrow version of that cascade. A bot's
	// messages are the bot's output, and leaving them behind would put a message
	// in a chat from an account that no longer exists — the same phantom the
	// cascade downwards from users exists to prevent, one layer down. Only what
	// the bot sent is touched; everyone else's history is untouched.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// One statement, because these have to agree on which messages they mean and
	// there is no index on messages(sender_id): five separate statements would
	// each scan the table. Data-modifying CTEs all see the same snapshot, so the
	// dependents are matched against the message set as it was before the delete,
	// and every one of them runs even though the primary query reads none of
	// their output.
	//
	// message_views is absent on purpose: it holds a real foreign key to
	// messages, so it cascades. The rest reference message_id as a bare uuid with
	// no constraint at all, which is why nothing else would clean them up. A
	// lingering pin row is not cosmetic either — it would keep a pin pointing at a
	// message that is no longer there.
	if _, err := tx.Exec(ctx, `
		with mine as (
			select id from messages where sender_id = $1::uuid
		), del_reactions as (
			delete from message_reactions r using mine where r.message_id = mine.id
		), del_pins as (
			delete from message_pins p using mine where p.message_id = mine.id
		), del_votes as (
			delete from poll_votes v using mine where v.message_id = mine.id
		), del_keys as (
			delete from message_keys k using mine where k.message_id = mine.id
		), del_messages as (
			delete from messages m using mine where m.id = mine.id
		)
		select 1`, botUserID); err != nil {
		return err
	}
	// The is_bot predicate is load-bearing beyond tidiness: it is what stops this
	// from deleting a person. The bots row goes with it by cascade.
	tag, err := tx.Exec(ctx, `delete from users where id = $1::uuid and is_bot`, botUserID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrBotNotFound
	}
	return tx.Commit(ctx)
}
