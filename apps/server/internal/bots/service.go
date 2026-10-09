// Package bots registers bot accounts and delivers work to them.
//
// A bot is a users row flagged is_bot (migration 0022). It joins conversations
// as an ordinary member and speaks through the ordinary messages pipeline, so
// this package owns three things and no more: the credentials, the queue, and
// the decision about which bots hear about a given message.
//
// It does not own message content, membership or permissions. Those belong to
// messages, chats and perms, and a bot gets exactly what a human member gets —
// no special case here relaxes anything.
//
// # The three constraints that shape this file
//
// A bot's own client_message_id. messages.Service.Send requires one, and the
// HTTP discussion route invents one server-side because an authenticated user
// making a single request does not benefit from the ceremony. A bot must supply
// its own and keep it: webhook delivery is at-least-once, and a per-attempt
// random key turns one retried command into two messages. This package therefore
// rejects a bot send with no client_message_id rather than papering over it.
//
// Authorize per send. A bot token is a long-lived credential and a webhook
// worker holds it for days, so membership is never cached anywhere in this
// package. Every send goes through messages.Service, which re-checks live.
//
// Attachments are owned by the bot. files.Resolve runs inside messages and
// validates ownership, so a bot cannot re-attach a photo a user uploaded. Copy
// on forward is the intended way to reuse one; there is no bypass here.
package bots

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"bloom/server/internal/audit"
	"bloom/server/internal/observability"
	"bloom/server/internal/perms"
	"bloom/server/internal/rpc"
	"bloom/server/internal/secret"
	"bloom/server/internal/store"
)

var (
	// ErrInvalid is bad input from the caller.
	ErrInvalid = errors.New("bots: invalid input")
	// ErrNotFound is a miss on the bot, or a bot the caller does not own. The
	// two are deliberately the same answer: telling a caller that a bot exists
	// but is not theirs is an oracle for enumerating bot ids.
	ErrNotFound = errors.New("bots: not found")
	// ErrNotAuthorized is a bad or rotated token. Also a flat "no" for the same
	// reason as ErrNotFound.
	ErrNotAuthorized = errors.New("bots: not authorized")
	// ErrForbidden is an authenticated caller who may not do this: a signed-in
	// person without the conversation permission to place or remove a bot.
	//
	// It is deliberately not ErrNotAuthorized. That one means "your credential
	// is bad" and answers 401, which would tell a correctly authenticated user
	// with an ordinary permission problem that their session was rejected — the
	// wrong problem, with the wrong remedy, and a 401 that invites a client to
	// re-login into the same refusal.
	ErrForbidden = errors.New("bots: not permitted in that conversation")
	// ErrNotMember is returned when a bot is asked to act in a conversation it
	// is not a member of, and when a callback is tapped in a conversation the
	// tapper cannot see.
	ErrNotMember = errors.New("bots: not a member of that conversation")
	// ErrNoSender is a wiring error: the service was never given a message
	// sender, so a bot cannot reply. It is distinct from every runtime failure
	// so that a missing SetSender cannot be mistaken for a rejected message.
	ErrNoSender = errors.New("bots: no message sender configured")
)

const (
	// queueDepth bounds one bot's pending updates. Beyond it the oldest are
	// dropped, on the same reasoning as the push fan-out cap: a bot that is not
	// polling must not be able to grow the server's memory. The difference from
	// push is that a dropped update is work that will never happen, so
	// BotUpdatesDropped counts it — push can recover a truncated fan-out from
	// the realtime path, and a bot cannot.
	queueDepth = 256

	// defaultLongPoll is how long GetUpdates blocks before returning empty. It
	// is below the usual 30s gateway timeout so a poller gets a reply and
	// re-polls rather than being cut off by infrastructure.
	defaultLongPoll = 25 * time.Second
	// maxLongPoll caps what a caller may ask for, so one client cannot hold a
	// connection open indefinitely and starve the pool.
	maxLongPoll = 60 * time.Second

	// webhookTimeout bounds a single delivery. A bot endpoint that hangs must
	// not hold a send open: dispatch happens after the message is committed, so
	// a slow webhook delays a user's request for no benefit.
	webhookTimeout = 5 * time.Second

	// webhookSecretBytes is the width of the path secret. 256 bits, matching
	// invite links, for the same reason: the secret is the only credential the
	// ingress has.
	webhookSecretBytes = 32

	// dispatchWorkers and dispatchQueue bound the background fan-out.
	//
	// A webhook delivery costs up to webhookTimeout, so doing it on the caller's
	// goroutine would let one slow bot hold a user's send open for five seconds
	// — and would abandon the delivery the moment the client disconnected, since
	// the request context is cancelled at that point. The work therefore happens
	// on a fixed pool instead.
	//
	// Fixed rather than unbounded because the alternative is worse than a
	// backlog: a goroutine per bot per message means a user who can send fast
	// enough can allocate memory faster than a slow bot can release it. A full
	// queue drops the command and counts it, which is the same at-least-once
	// tradeoff the per-bot update queue already makes.
	dispatchWorkers = 8
	dispatchQueue   = 64
)

// MessageSender is the part of messages.Service a bot needs.
//
// Declared here rather than imported so bots does not depend on messages, and
// the cycle is broken in one place (messages.SetBotDispatcher) rather than two.
// A fake satisfying this is all the unit tests need.
type MessageSender interface {
	Send(ctx context.Context, senderID string, req *rpc.SendMessage) (*rpc.Message, bool, error)
	// EditOwn, not Edit: see its doc comment. A bot rewrites its own message and
	// nothing else, so the narrow rule is what the interface asks for rather than
	// something the bots package has to remember to enforce.
	EditOwn(ctx context.Context, senderID, chatID, msgID string, newContent *rpc.MessageContent) (*rpc.Message, error)
}

// Update is one unit of work handed to a bot. It is the whole contract between
// Bloom and a bot: JSON-serialisable, additive-friendly, and carrying only what
// a bot needs to decide whether to answer.
type Update struct {
	// UpdateID is stable across redeliveries of the same event. A bot that
	// retries should persist it and treat a repeat as a repeat.
	UpdateID string `json:"update_id"`
	// Kind is "message" for a command, "callback" for a button tap.
	Kind string `json:"kind"`
	// ConversationID and MessageID locate the event. MessageID is the message
	// that triggered it, not the bot's reply.
	ConversationID string `json:"conversation_id"`
	MessageID      string `json:"message_id"`
	// Seq is the triggering message's sequence number, which is what a bot
	// should store for ordering. MessageID and Seq are both given because
	// ordering by an opaque uuid is not possible and re-reading for it is a
	// round trip per command.
	Seq int64 `json:"seq"`
	// UserID and Username are who triggered it. Username is informational.
	UserID   string `json:"user_id"`
	Username string `json:"username,omitempty"`
	// Text is the command body, or the button label for a callback. CallbackData
	// is set only for Kind == "callback".
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	SentAt       int64  `json:"sent_at"`
}

// Service is the bot registry and update router.
type Service struct {
	db      *store.DB
	rdb     *redis.Client
	metrics *observability.Metrics
	// sender is set after construction with SetSender, for the reason in the
	// package comment.
	sender MessageSender
	audit  audit.Recorder
	// httpc is indirected so tests can assert on a delivery without a listener.
	httpc *http.Client
	now   func() time.Time
	// dispatchCh and wg own the background fan-out pool; see dispatchWorkers.
	dispatchCh chan dispatchJob
	wg         sync.WaitGroup
}

// New builds the service. sender is wired later; see SetSender.
func New(db *store.DB, rdb *redis.Client, metrics *observability.Metrics) *Service {
	s := &Service{
		db:         db,
		rdb:        rdb,
		metrics:    metrics,
		httpc:      newWebhookClient(),
		now:        time.Now,
		dispatchCh: make(chan dispatchJob, dispatchQueue),
	}
	s.wg.Add(dispatchWorkers)
	for i := 0; i < dispatchWorkers; i++ {
		go s.dispatchWorker()
	}
	return s
}

// dispatchJob is one queued fan-out: the bots to tell and the update to tell
// them about.
type dispatchJob struct {
	// ctx is the request context the job was queued from, kept only for its
	// values. It is not used as-is: the worker detaches cancellation from it so a
	// client disconnecting cannot abandon an accepted delivery.
	ctx     context.Context
	members []store.BotMember
	update  Update
}

// dispatchWorker drains the queue. Each job is independent, so one slow bot only
// delays the jobs behind it, never the workers beside it.
func (s *Service) dispatchWorker() {
	defer s.wg.Done()
	for job := range s.dispatchCh {
		// WithoutCancel: the job outlives the request that queued it, so the
		// caller's context being cancelled at the end of their HTTP request must
		// not abandon a delivery that has already been accepted. The webhook
		// client still bounds it.
		if err := s.fanOut(context.WithoutCancel(job.ctx), job.members, job.update); err != nil {
			slog.Warn("bots: command fan-out failed", "update", job.update.UpdateID, "err", err)
		}
	}
}

// enqueueDispatch hands a fan-out to the pool and returns immediately.
//
// The returned error covers only whether the job was accepted, never whether it
// was delivered: the caller is a message send that has already committed, and it
// has no way to act on a delivery result that arrives later.
func (s *Service) enqueueDispatch(ctx context.Context, members []store.BotMember, u Update) error {
	select {
	case s.dispatchCh <- dispatchJob{ctx: ctx, members: members, update: u}:
		return nil
	default:
		if s.metrics != nil {
			s.metrics.BotCommandsDropped.Inc()
		}
		slog.Warn("bots: dispatch queue full, dropping command",
			"update", u.UpdateID, "queue", dispatchQueue)
		return fmt.Errorf("%w: bot dispatch queue is full", ErrInvalid)
	}
}

// Stop shuts the dispatch pool down and waits for the jobs already queued to
// finish, so a bot does not lose a command to an in-flight shutdown.
func (s *Service) Stop() {
	close(s.dispatchCh)
	s.wg.Wait()
}

// SetSender installs the message sender. It is separate from New because
// messages.Service needs a bots dispatcher at the same time bots needs a message
// sender, and one of the two links has to be closed after both objects exist.
func (s *Service) SetSender(m MessageSender) { s.sender = m }

// SetAuditRecorder installs the optional audit recorder, on the same terms as
// the other services: nil means the events are simply not written, and a failed
// write never fails the operation.
func (s *Service) SetAuditRecorder(r audit.Recorder) { s.audit = r }

// SetHTTPClient replaces the webhook client, for tests.
func (s *Service) SetHTTPClient(c *http.Client) { s.httpc = c }

// queueKey is the Redis list backing one bot's long-poll.
func queueKey(botUserID string) string { return "bots:updates:" + botUserID }

// ---------------------------------------------------------------------------
// Registration and credentials
// ---------------------------------------------------------------------------

// RegisterInput describes a new bot.
type RegisterInput struct {
	Username    string
	DisplayName string
}

// Register creates a bot owned by ownerID and returns it with its first token.
//
// The token is returned exactly once and is never recoverable afterwards —
// only its sha256 and an argon2id verifier are stored. A caller that loses it
// must rotate, which is why RotateToken exists rather than a "show token" call.
func (s *Service) Register(ctx context.Context, ownerID string, in RegisterInput) (*store.Public, string, error) {
	username := strings.TrimSpace(strings.ToLower(in.Username))
	if username == "" || len(username) > 32 {
		return nil, "", fmt.Errorf("%w: username must be 1-32 characters", ErrInvalid)
	}
	for _, r := range username {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '.') {
			return nil, "", fmt.Errorf("%w: username may only contain a-z, 0-9, dot and underscore", ErrInvalid)
		}
	}
	display := strings.TrimSpace(in.DisplayName)
	if display == "" {
		display = username
	}
	if len([]rune(display)) > 64 {
		return nil, "", fmt.Errorf("%w: display_name too long", ErrInvalid)
	}

	token, err := secret.New()
	if err != nil {
		return nil, "", err
	}
	hash, err := secret.Hash(token)
	if err != nil {
		return nil, "", err
	}
	bot, err := s.db.CreateBot(ctx, store.CreateBotParams{
		OwnerID:     ownerID,
		Username:    username,
		DisplayName: display,
		TokenLookup: secret.LookupHash(token),
		TokenHash:   hash,
	})
	if err != nil {
		return nil, "", err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      ownerID,
		Action:     audit.ActionBotCreate,
		TargetKind: audit.TargetBot,
		TargetID:   bot.UserID,
		Detail:     map[string]any{"username": bot.Username},
	})
	pub := bot.Public()
	return &pub, token, nil
}

// RotateToken issues a new token and invalidates the current one immediately.
// There is no overlap window: a token that may have leaked must stop working at
// the moment the owner asks, not at some later expiry.
func (s *Service) RotateToken(ctx context.Context, ownerID, botUserID string) (string, error) {
	if _, err := s.db.BotByOwner(ctx, ownerID, botUserID); err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return "", ErrNotFound
		}
		return "", err
	}
	token, err := secret.New()
	if err != nil {
		return "", err
	}
	hash, err := secret.Hash(token)
	if err != nil {
		return "", err
	}
	if err := s.db.RotateBotToken(ctx, botUserID, secret.LookupHash(token), hash); err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return "", ErrNotFound
		}
		return "", err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      ownerID,
		Action:     audit.ActionBotTokenRotate,
		TargetKind: audit.TargetBot,
		TargetID:   botUserID,
	})
	return token, nil
}

// Delete removes a bot. Its users row cascades, so its conversation memberships
// go with it and it stops being dispatched to immediately.
func (s *Service) Delete(ctx context.Context, ownerID, botUserID string) error {
	if _, err := s.db.BotByOwner(ctx, ownerID, botUserID); err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return ErrNotFound
		}
		return err
	}
	if err := s.db.DeleteBot(ctx, botUserID); err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return ErrNotFound
		}
		return err
	}
	// The queue outlives the bot row in Redis, so drop it. Without this a
	// deleted bot's pending commands sit in memory until they age out of
	// whatever TTL happens to be on the list, which is none.
	s.rdb.Del(ctx, queueKey(botUserID))
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      ownerID,
		Action:     audit.ActionBotDelete,
		TargetKind: audit.TargetBot,
		TargetID:   botUserID,
	})
	return nil
}

// Get returns one of the owner's bots, credentials stripped.
func (s *Service) Get(ctx context.Context, ownerID, botUserID string) (*store.Public, error) {
	bot, err := s.db.BotByOwner(ctx, ownerID, botUserID)
	if err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	pub := bot.Public()
	return &pub, nil
}

// List returns the owner's bots, newest first.
func (s *Service) List(ctx context.Context, ownerID string) ([]store.Public, error) {
	rows, err := s.db.ListBotsOwnedBy(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	out := make([]store.Public, 0, len(rows))
	for _, b := range rows {
		out = append(out, b.Public())
	}
	return out, nil
}

// SetWebhook points a bot at a delivery URL, or clears it with an empty url. It
// returns the path secret, which is also returned only once.
//
// An https url is required. A bot endpoint is a server making an outbound
// request to a URL an authenticated user supplied, which is an SSRF primitive
// unless the scheme is constrained — file:// and gopher:// read local state,
// and a bare http target on a private address reaches the metadata service.
func (s *Service) SetWebhook(ctx context.Context, ownerID, botUserID, url string) (string, error) {
	if _, err := s.db.BotByOwner(ctx, ownerID, botUserID); err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return "", ErrNotFound
		}
		return "", err
	}
	url = strings.TrimSpace(url)
	if url == "" {
		if err := s.db.SetBotWebhook(ctx, botUserID, "", nil); err != nil {
			return "", err
		}
		audit.Record(ctx, s.audit, audit.Entry{
			Actor: ownerID, Action: audit.ActionBotWebhookSet,
			TargetKind: audit.TargetBot, TargetID: botUserID,
			Detail: map[string]any{"cleared": true},
		})
		return "", nil
	}
	if err := validateWebhookURL(ctx, url); err != nil {
		return "", err
	}
	secretToken, err := secret.New()
	if err != nil {
		return "", err
	}
	if err := s.db.SetBotWebhook(ctx, botUserID, url, secret.LookupBytes(secretToken)); err != nil {
		return "", err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor: ownerID, Action: audit.ActionBotWebhookSet,
		TargetKind: audit.TargetBot, TargetID: botUserID,
		// The URL is recorded because it is already stored verbatim in the bots
		// row, so the audit entry adds no exposure. The secret is not recorded
		// and never leaves the store as anything but a digest.
		Detail: map[string]any{"url": url},
	})
	return secretToken, nil
}

// AddToChat adds the bot to a conversation the caller belongs to.
// requireCanManageBotPlacement authorises a conversation-scoped bot change
// against the same permission model every other member change uses, rather than a
// bot-specific rule.
//
// It reads the caller's own membership row and asks the shared perms package what
// that membership actually grants, so a revoked CanManageMembers, an owner who is
// not in the chat at all, and a plain member are all refused by the same code that
// governs adding a human. Duplicating the check here would be a second answer to
// "may this person change this chat's members", and the two would drift.
//
// A direct conversation is the one case where membership alone is enough, and
// deliberately so. It has exactly two participants, no third party to protect,
// and no member-management permission at all — CanManageMembers is a group and
// channel permission, and asking for it here would make it impossible to put a
// bot in a 1:1 while leaving every other participant-managed conversation
// properly guarded. The non-member case still fails, which is the half that
// matters: a stranger cannot reach into a conversation they are not in.
func (s *Service) requireCanManageBotPlacement(ctx context.Context, userID, chatID string) error {
	row, err := s.db.MemberAuthz(ctx, userID, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotMember
	}
	if err != nil {
		return err
	}
	if row.Kind == "direct" {
		return nil
	}
	set := perms.EffectiveFromKeys(row.Kind, perms.Role(row.Role), row.Grant, row.Revoke)
	if !set.Has(perms.CanManageMembers) {
		return ErrForbidden
	}
	return nil
}

func (s *Service) AddToChat(ctx context.Context, ownerID, chatID, botUserID string) error {
	// Ownership of the bot and authority over the conversation are separate
	// questions, and both are required. Answering only the first lets anyone who
	// owns a bot add it to a stranger's channel, or remove a stranger's bot from
	// one, since bot ownership is not a conversation permission.
	if err := s.requireCanManageBotPlacement(ctx, ownerID, chatID); err != nil {
		return err
	}
	if _, err := s.db.BotByOwner(ctx, ownerID, botUserID); err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return ErrNotFound
		}
		return err
	}
	if _, err := s.db.AddBotToChat(ctx, chatID, botUserID); err != nil {
		switch {
		case errors.Is(err, store.ErrNotBot):
			return ErrInvalid
		case errors.Is(err, store.ErrBotNotFound):
			return ErrNotFound
		}
		return err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor: ownerID, Action: audit.ActionBotAddToChat,
		TargetKind: audit.TargetChat, TargetID: chatID,
		Detail: map[string]any{"bot_user_id": botUserID},
	})
	return nil
}

// RemoveFromChat removes a bot's membership and its can_post grant together.
func (s *Service) RemoveFromChat(ctx context.Context, ownerID, chatID, botUserID string) error {
	if err := s.requireCanManageBotPlacement(ctx, ownerID, chatID); err != nil {
		return err
	}
	if _, err := s.db.BotByOwner(ctx, ownerID, botUserID); err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return ErrNotFound
		}
		return err
	}
	if _, err := s.db.RemoveBotFromChat(ctx, chatID, botUserID); err != nil {
		return err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor: ownerID, Action: audit.ActionBotRemoveFromChat,
		TargetKind: audit.TargetChat, TargetID: chatID,
		Detail: map[string]any{"bot_user_id": botUserID},
	})
	return nil
}

// ---------------------------------------------------------------------------
// Authentication
// ---------------------------------------------------------------------------

// Authenticate resolves a presented bot token to its bot.
//
// The lookup is by indexed sha256 and the proof is the argon2id verifier, so a
// presented token is never compared to a stored one and there is nothing for a
// timing side channel to observe. A miss and a bad verifier are the same error.
func (s *Service) Authenticate(ctx context.Context, token string) (*store.Bot, error) {
	if token == "" {
		return nil, ErrNotAuthorized
	}
	bot, err := s.db.BotByTokenLookup(ctx, secret.LookupHash(token))
	if err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			// Still spend the argon2 work so that "no such bot" and "wrong
			// token" are not distinguishable by response time. The cost is one
			// hash on a miss, which is the point of having a hash to compare.
			_, _ = secret.Hash(token)
			return nil, ErrNotAuthorized
		}
		return nil, err
	}
	if !secret.Verify(token, bot.TokenHash) {
		return nil, ErrNotAuthorized
	}
	return bot, nil
}

// AuthenticateSecret resolves a webhook path secret to its bot, for the public
// ingress route.
func (s *Service) AuthenticateSecret(ctx context.Context, botUserID, secretToken string) (*store.Bot, error) {
	bot, err := s.db.BotByID(ctx, botUserID)
	if err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if len(bot.WebhookSecretHash) == 0 {
		// A bot with a url but no secret hash cannot be reached by webhook at
		// all. Refusing rather than allowing is what keeps a bot that was
		// created before secrets existed from being an open ingress.
		return nil, ErrNotAuthorized
	}
	// The stored value is a sha256 digest, so the comparison is a fixed-length
	// equality on a digest of the presented secret. That is the same property
	// invite links rely on.
	if !bytes.Equal(bot.WebhookSecretHash, secret.LookupBytes(secretToken)) {
		return nil, ErrNotAuthorized
	}
	return bot, nil
}

// ---------------------------------------------------------------------------
// Sending
// ---------------------------------------------------------------------------

// SendRequest is a bot's attempt to post a message.
type SendRequest struct {
	ConversationID string
	// ClientMessageID is required and must be stable across retries. See the
	// package comment: this is the difference between at-least-once delivery and
	// duplicate messages.
	ClientMessageID string
	Content         *rpc.MessageContent
	ReplyToSeq      *uint64
}

// Send posts a message as the bot.
//
// Membership is not checked here. It is checked inside messages.Service, live,
// on every send — which is the only place the check is worth having, because a
// bot token outlives any cache this package could keep.
func (s *Service) Send(ctx context.Context, botUserID string, req SendRequest) (*rpc.Message, error) {
	if s.sender == nil {
		return nil, ErrNoSender
	}
	if strings.TrimSpace(req.ClientMessageID) == "" {
		// Refused rather than generated. The discussion route generates one
		// because an authenticated human making one request gains nothing by
		// being made to supply it; a bot retrying a webhook must not be given
		// a fresh key each attempt.
		return nil, fmt.Errorf("%w: client_message_id is required and must be stable across retries", ErrInvalid)
	}
	if _, err := uuid.Parse(req.ClientMessageID); err != nil {
		return nil, fmt.Errorf("%w: malformed client_message_id", ErrInvalid)
	}
	msg, _, err := s.sender.Send(ctx, botUserID, &rpc.SendMessage{
		ConversationId:  req.ConversationID,
		ClientMessageId: req.ClientMessageID,
		Content:         req.Content,
		ReplyToSeq:      req.ReplyToSeq,
	})
	if err != nil {
		return nil, err
	}
	return msg, nil
}

// Edit rewrites one of the bot's own messages.
//
// This is what makes an inline keyboard a conversation rather than a series of
// announcements: a button tap can change the message the button is attached to,
// so the reply updates in place instead of stacking a new one under the old.
//
// The scope is messages.EditOwn, not Edit, so this can never become a way to
// rewrite somebody else's message however the bot's role is configured. That is
// the whole reason the narrow method exists: CanEdit is CanDelete, so the
// ordinary edit path would hand any bot holding can_delete_others a moderation
// capability it does not have today.
//
// Publishing the result is the caller's job, on the same terms as Send: this
// package does not know how a change reaches a client, and the send path already
// established that the HTTP handler owns the fan-out. A caller that forgets
// leaves the edit in the database and invisible, which is why Send's doc says
// the same thing.
func (s *Service) Edit(ctx context.Context, botUserID, conversationID, messageID string, content *rpc.MessageContent) (*rpc.Message, error) {
	if s.sender == nil {
		return nil, ErrNoSender
	}
	return s.sender.EditOwn(ctx, botUserID, conversationID, messageID, content)
}
