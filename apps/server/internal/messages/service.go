// Package messages implements the realtime message pipeline: validated sends
// through the transactional per-chat sequence allocator, edits, soft deletes,
// read/delivered receipts, pagination and difference sync. Wire (proto) types
// are converted here so callers never touch the DB row shape.
package messages

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"

	"bloom/server/internal/audit"
	"bloom/server/internal/observability"
	"bloom/server/internal/perms"
	"bloom/server/internal/ratelimit"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

const (
	maxTextLen         = 4096
	maxCaptionLen      = 1024
	maxTextEntities    = 1000
	maxVoiceDurationMs = 15 * 60 * 1000 // 15 minutes of recorded audio
	// Round video is a chat bubble, not a video platform: a minute is long
	// enough to say something and short enough that the upload stays inside
	// MaxUploadBytes. Enforced here so a modified client cannot bypass it.
	maxVideoDurationMs = 60 * 1000
	maxLocationNameLen = 200
	maxPollQuestionLen = 200
	maxPollOptionLen   = 80
	minPollOptions     = 2
	maxPollOptions     = 10

	// Inline keyboards are bot-authored, which does not make them trustworthy:
	// a bot is a third party whose webhook output reaches every member of a
	// chat, and its author chose neither the label lengths nor the payload
	// sizes. These bounds are enforced here rather than trusted to the bot
	// SDK for the same reason maxVideoDurationMs is -- the client sending the
	// request is the bot, and "my bot is well behaved" is not a check.
	//
	// The row and label caps are generous for a tappable button and small
	// enough that a keyboard cannot be used to push a wall of text or a
	// megabyte of JSON into every message list that renders it.
	maxKeyboardRows    = 10
	maxButtonsPerRow   = 4
	maxButtonLabelLen  = 64
	maxCallbackDataLen = 64
	// A keyboard with no rows is a text message with dead weight attached, and
	// the client would render the text with an empty gap under it.
	minKeyboardRows = 1
)

var (
	ErrInvalid  = errors.New("messages: invalid input")
	ErrNotFound = errors.New("messages: not found")
	// ErrNotOwned is for resources whose identity is the sender's and cannot be
	// delegated (a poll's creator, who alone may close it). Moderating someone
	// else's message is governed by permissions and reports ErrForbidden.
	ErrNotOwned  = errors.New("messages: resource belongs to another member")
	ErrForbidden = errors.New("messages: not permitted in this conversation")
	// ErrDiscussionsDisabled is returned when a reply is attempted in a channel
	// whose discussions an admin has switched off. It is deliberately distinct
	// from ErrForbidden: the user may well hold CanComment, and the difference
	// decides whether a client says "an admin turned this off" or "you cannot
	// do this", which are different things to the person reading them.
	ErrDiscussionsDisabled = errors.New("messages: discussions are disabled in this channel")
)

// MediaResolver resolves a file reference to its authoritative wire form. The
// files service implements it (ownership validated, metadata read from the
// DB rather than trusted from the client).
type MediaResolver interface {
	Resolve(ctx context.Context, ownerID, fileID string) (*rpc.File, error)
}

// BotDispatcher is handed a text message that may be a command. The bots
// package implements it.
//
// It is an interface for the same reason MediaResolver is: bots needs
// messages.Service.Send to reply, so one of the two has to depend on an
// interface rather than the other, and this is the direction that keeps
// messages free of any knowledge of bots. The setter exists so the link can be
// closed after both objects are built.
//
// The argument carries only what a bot needs to decide whether to answer, and
// the fan-out to individual bots happens inside the implementation — so the send
// path pays one call, not one call per bot, and pays nothing at all in a
// conversation with no bots.
type BotDispatcher interface {
	DispatchCommand(ctx context.Context, cmd BotCommand) error
}

// BotCommand is a committed text message offered to the bots in its
// conversation.
//
// SenderUsername is deliberately absent. Resolving it costs a query on every
// send, and the only conversations that need it are the ones with a bot in
// them, so the implementation resolves it after it has established that there
// is a bot to tell.
type BotCommand struct {
	ConversationID string
	MessageID      string
	Seq            int64
	Text           string
	SenderID       string
}

type Service struct {
	db      *store.DB
	metrics *observability.Metrics
	files   MediaResolver
	// bots is optional and set after construction, on the same terms as audit:
	// nil means commands are not dispatched and every other send is unaffected.
	bots BotDispatcher

	// audit is optional and set after construction, on the same terms as the
	// chats service's: nil means the moderation events are simply not written.
	audit audit.Recorder

	// sendLimiter bounds how fast one user may create messages, across all their
	// conversations. It is optional and set after construction, because the send
	// limiter needs the same Redis client the rest of the realtime stack holds
	// and the package deliberately does not own one.
	//
	// Why it is per-user rather than per-conversation: a per-chat ceiling is
	// trivially defeated by spreading sends across the chats a user belongs to,
	// and the cost being bounded is not one chat but the server as a whole --
	// every send is a transaction, a realtime fan-out and usually a push. A user
	// in a 200k-member channel who is limited only by that channel's slow mode
	// can still drive one message per slow-mode interval in each of hundreds of
	// chats, and the sum is the load the server actually has to serve.
	//
	// It is keyed on the user rather than the address, so it applies equally to
	// a caller behind NAT and to a WebSocket client, and a user cannot raise
	// their own budget by reconnecting.
	sendLimiter *ratelimit.Limiter

	// now is the clock, indirected so slow mode can be tested against a
	// 30-second window without a 30-second test. Production always reads
	// time.Now; nothing else may set it.
	now func() time.Time
}

func New(db *store.DB, metrics *observability.Metrics, files MediaResolver) *Service {
	return &Service{db: db, metrics: metrics, files: files, now: time.Now}
}

// SetSendLimiter installs the per-user send throttle. A nil limiter disables the
// throttle, which is only appropriate for tests and for a process built without
// Redis -- the same optional-dependency contract the audit recorder and the bot
// dispatcher use.
func (s *Service) SetSendLimiter(l *ratelimit.Limiter) { s.sendLimiter = l }

// SetAuditor wires the audit recorder in after construction.
func (s *Service) SetAuditor(a audit.Recorder) { s.audit = a }

// SetBotDispatcher installs the bot command dispatcher. It is called after
// construction because bots.Service needs this service to reply, and the two
// cannot both be constructor arguments.
func (s *Service) SetBotDispatcher(d BotDispatcher) { s.bots = d }

// authorize resolves the caller's permission set in a conversation.
//
// Every conversation-scoped entry point runs it, so the service enforces its own
// invariant instead of trusting whichever transport called in: the HTTP
// handlers check Chats.Access on each request, but the WebSocket gateway
// authorizes from the chatIDs snapshot taken at connect time, which is never
// refreshed. A live DB check here keeps a stale snapshot (or a future caller
// with no handler-level check) from being able to read or mutate a thread the
// user has left.
//
// It resolves a full permission set rather than testing membership so a group
// or channel's rules live in one place (perms) instead of being re-derived at
// every call site, and so a caller that needs to make a decision against
// another member's id — editing or deleting someone's message — can ask the
// set instead of getting a bare yes/no back.
//
// A non-member gets ErrNotFound rather than a distinct "forbidden" error so
// the response does not confirm that the conversation exists. A member who
// lacks the permission gets ErrForbidden, which does confirm membership and so
// is only ever returned to someone who already knows the chat exists.
func (s *Service) authorize(ctx context.Context, userID, chatID string, need perms.Permission) (perms.Set, error) {
	if chatID == "" {
		return nil, fmt.Errorf("%w: conversation_id required", ErrInvalid)
	}
	row, err := s.db.MemberAuthz(ctx, userID, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("messages: membership check: %w", err)
	}
	set := perms.EffectiveFromKeys(row.Kind, perms.Role(row.Role), row.Grant, row.Revoke)
	if need != "" && !set.Has(need) {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, need)
	}
	return set, nil
}

// requireMember asserts only that the caller is a member. Reads and the
// participation actions that are not a post (reactions, poll votes, read
// receipts) have no permission of their own — a member of a channel can react
// to a post without being allowed to publish one.
func (s *Service) requireMember(ctx context.Context, userID, chatID string) error {
	_, err := s.authorize(ctx, userID, chatID, "")
	return err
}

// SlowModeError reports that a member tried to post inside their slow-mode
// window. It carries the remaining wait so a client can show a countdown and
// re-enable its composer, rather than a client guessing a fixed delay and
// failing again.
type SlowModeError struct {
	RetryAfter time.Duration
}

func (e *SlowModeError) Error() string {
	return fmt.Sprintf("messages: slow mode, retry in %s", e.RetryAfter.Round(time.Second))
}

// Is lets errors.Is(err, ErrSlowMode) match, matching how the rest of this
// package's sentinel errors are tested.
func (e *SlowModeError) Is(target error) bool { return target == ErrSlowMode }

// ErrSlowMode is the sentinel for a slow-mode rejection; use errors.As to read
// the remaining wait from the SlowModeError itself.
var ErrSlowMode = errors.New("messages: slow mode active")

// ErrSendRateLimited is returned when a user exceeds the per-user send budget.
// It is deliberately distinct from ErrSlowMode: slow mode is a per-conversation
// setting an admin chose, this is a server-wide ceiling, and a client told
// "slow mode" when it was throttled would point the user at the wrong setting.
var ErrSendRateLimited = errors.New("messages: sending too fast")

// ThrottleError reports that the send budget is exhausted and carries the wait
// until the next slot frees, so a client can disable its composer and re-enable
// it on a timer instead of hammering the endpoint and being refused again.
//
// Like SlowModeError it is a typed error behind a sentinel, because "how long"
// is part of the answer and a bare error cannot carry it.
type ThrottleError struct {
	RetryAfter time.Duration
}

func (e *ThrottleError) Error() string {
	return fmt.Sprintf("messages: rate limited, retry in %s", e.RetryAfter.Round(time.Second))
}

// Is lets errors.Is(err, ErrSendRateLimited) match.
func (e *ThrottleError) Is(target error) bool { return target == ErrSendRateLimited }

// allowSend charges one send against the sender's budget.
//
// It runs before any work -- before the permission check, before content
// resolution, before the transaction -- because its purpose is to keep a
// flooding client from reaching the database at all. An authorized user and an
// unauthorized one are throttled identically, which is the point: the ceiling is
// on the caller's throughput, not on the outcome of the request.
//
// The budget is charged, not merely checked, so a burst is capped even when the
// sends it contains would have been rejected anyway. Not charging refusals
// instead would let a client whose messages are all rejected keep probing the
// database for free, which is the traffic the limiter exists to remove.
//
// An error from Redis fails open. The alternative -- refusing sends whenever
// the limiter is unreachable -- turns a cache outage into a total messaging
// outage, and the underlying budget is already bounded per conversation by slow
// mode and by the row lock the insert takes. The failure is logged so a
// degraded Redis is visible rather than silent.
func (s *Service) allowSend(ctx context.Context, senderID string) error {
	if s.sendLimiter == nil {
		return nil
	}
	ok, _, err := s.sendLimiter.Allow(ctx, senderID)
	if err != nil {
		slog.Warn("send throttle unavailable, allowing", "err", err)
		return nil
	}
	if ok {
		return nil
	}
	s.metrics.Throttled.WithLabelValues(s.sendLimiter.Name()).Inc()
	wait, err := s.sendLimiter.RetryAfter(ctx, senderID)
	if err != nil {
		// The caller still gets a throttle; it just gets the window length as the
		// hint rather than the exact slot. Refusing to say anything would be worse
		// than being a little imprecise.
		slog.Warn("send throttle could not compute retry-after", "err", err)
		wait = time.Minute
	}
	return &ThrottleError{RetryAfter: wait}
}

// Send persists a message and returns created=false when the supplied
// client_message_id was already accepted (idempotent retry).
// commandPrefix is the character that marks a text message as addressed to a
// bot. It is a single leading slash and nothing looser: a bot that answers
// ordinary prose would be a bot that interrupts conversations it is merely
// present in.
const commandPrefix = "/"

// dispatchBotCommand offers a newly committed message to the bots in its
// conversation, if it is addressed to one.
func (s *Service) dispatchBotCommand(ctx context.Context, m *rpc.Message) {
	if s.bots == nil {
		return
	}
	text := m.GetContent().GetText().GetText()
	if !strings.HasPrefix(text, commandPrefix) {
		// Not a command. This is the overwhelmingly common case, and it is
		// checked before anything is looked up, so a conversation with no bots
		// and no command prefix costs one string comparison.
		return
	}
	if err := s.bots.DispatchCommand(ctx, BotCommand{
		ConversationID: m.GetConversationId(),
		MessageID:      m.GetId(),
		Seq:            int64(m.GetSeq()),
		Text:           text,
		SenderID:       m.GetSenderId(),
	}); err != nil {
		slog.Warn("bots: command dispatch failed", "chat", m.GetConversationId(), "err", err)
	}
}

func (s *Service) Send(ctx context.Context, senderID string, req *rpc.SendMessage) (*rpc.Message, bool, error) {
	if req.GetConversationId() == "" {
		return nil, false, fmt.Errorf("%w: conversation_id required", ErrInvalid)
	}
	if req.ClientMessageId == "" {
		return nil, false, fmt.Errorf("%w: client_message_id required", ErrInvalid)
	}
	if _, err := uuid.Parse(req.ClientMessageId); err != nil {
		return nil, false, fmt.Errorf("%w: malformed client_message_id", ErrInvalid)
	}
	if err := s.allowSend(ctx, senderID); err != nil {
		return nil, false, err
	}
	set, err := s.authorize(ctx, senderID, req.ConversationId, perms.CanPost)
	if err != nil {
		return nil, false, err
	}
	contentBytes, kind, err := s.resolveContent(ctx, senderID, req.GetContent())
	if err != nil {
		return nil, false, err
	}
	var replyPtr *int64
	if req.ReplyToSeq != nil {
		v := int64(*req.ReplyToSeq)
		replyPtr = &v
	}

	var created bool
	var row *store.MessageRow
	// One instant for the whole attempt. Reading the clock twice would let a
	// send straddle a tick and be measured against a different "now" than the
	// timestamp it records, which is the kind of drift that only shows up as a
	// user reporting slow mode that is off by a second.
	now := s.now()
	err = s.db.WithTx(ctx, func(tx pgx.Tx) error {
		// Slow mode is the first statement of the transaction, and it takes the
		// conversation row lock itself, so two rapid sends into one chat are
		// serialized and cannot both pass the window. exempt is CanEditChat
		// because that is precisely the permission whose business is the chat's
		// settings including slow mode: anyone who could turn it off is not
		// governed by it, so a moderator is never stuck unable to post in a
		// group they moderate.
		state, err := s.db.CheckSlowModeTx(ctx, tx, req.ConversationId, senderID,
			req.ClientMessageId, set.Has(perms.CanEditChat), now)
		if err != nil {
			return err
		}
		if state.Blocked {
			return &SlowModeError{RetryAfter: state.RetryAfter}
		}
		c, r, err := s.db.InsertMessageTx(ctx, tx,
			req.ConversationId, senderID, req.ClientMessageId, kind, contentBytes, replyPtr, nil, nil)
		if err != nil {
			return err
		}
		created, row = c, r
		if !created {
			// An idempotent retry: the message already exists, so stamping a send
			// would extend the sender's window for a message they did not just
			// post.
			return nil
		}
		return s.db.RecordSendTx(ctx, tx, req.ConversationId, senderID, now)
	})
	if err != nil {
		return nil, false, err
	}
	if created {
		s.metrics.MessagesSent.Inc()
	}
	out := Proto(row)
	// After the commit, and outside it. A bot that is slow, or a webhook that
	// hangs, must not be able to fail or delay the user's message: the row is
	// already durable and already fanned out. A dispatch failure is logged and
	// counted, never returned, because by this point there is nothing the
	// sender could do about it.
	s.dispatchBotCommand(ctx, out)
	if out.GetContent().GetPoll() != nil {
		if err := s.attachPoll(ctx, req.ConversationId, out, senderID); err != nil {
			return nil, false, err
		}
	}
	return out, created, nil
}

// Forward copies an existing message into another conversation. The copy keeps
// the source's kind and content verbatim and carries a forwarded_from marker
// pointing back at the original. Like Send, it is idempotent on the client's
// client_message_id and returns created=false on a retry.
func (s *Service) Forward(ctx context.Context, senderID string, req *rpc.ForwardMessage) (*rpc.Message, bool, error) {
	if req.GetConversationId() == "" || req.GetSourceConversationId() == "" {
		return nil, false, fmt.Errorf("%w: conversation required", ErrInvalid)
	}
	if req.GetSourceMessageId() == "" {
		return nil, false, fmt.Errorf("%w: source message required", ErrInvalid)
	}
	if req.ClientMessageId == "" {
		return nil, false, fmt.Errorf("%w: client_message_id required", ErrInvalid)
	}
	if _, err := uuid.Parse(req.ClientMessageId); err != nil {
		return nil, false, fmt.Errorf("%w: malformed client_message_id", ErrInvalid)
	}
	if _, err := uuid.Parse(req.SourceMessageId); err != nil {
		return nil, false, fmt.Errorf("%w: malformed source_message_id", ErrInvalid)
	}
	if err := s.allowSend(ctx, senderID); err != nil {
		return nil, false, err
	}
	// The forwarder must be able to read the source (source-chat membership)
	// and place the copy — which in a channel is a permission, not just a
	// membership, so forwarding into a broadcast-only channel is refused for a
	// subscriber even though they can read it.
	if err := s.requireMember(ctx, senderID, req.SourceConversationId); err != nil {
		return nil, false, err
	}
	if _, err := s.authorize(ctx, senderID, req.ConversationId, perms.CanPost); err != nil {
		return nil, false, err
	}
	src, err := s.db.MessageByID(ctx, req.SourceConversationId, req.SourceMessageId)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	if src.DeletedAt != nil {
		return nil, false, ErrNotFound
	}
	ref, err := protojson.Marshal(&rpc.ForwardRef{
		ConversationId: src.ConversationID,
		MessageId:      src.ID,
		Seq:            uint64(src.Seq),
		SenderId:       src.SenderID,
	})
	if err != nil {
		return nil, false, err
	}
	var replyPtr *int64
	if req.ReplyToSeq != nil {
		v := int64(*req.ReplyToSeq)
		replyPtr = &v
	}
	var created bool
	var row *store.MessageRow
	err = s.db.WithTx(ctx, func(tx pgx.Tx) error {
		c, r, err := s.db.InsertMessageTx(ctx, tx,
			req.ConversationId, senderID, req.ClientMessageId, src.Kind, src.Content, replyPtr, ref, nil)
		created, row = c, r
		return err
	})
	if err != nil {
		return nil, false, err
	}
	if created {
		s.metrics.MessagesSent.Inc()
	}
	out := Proto(row)
	// After the commit, and outside it. A bot that is slow, or a webhook that
	// hangs, must not be able to fail or delay the user's message: the row is
	// already durable and already fanned out. A dispatch failure is logged and
	// counted, never returned, because by this point there is nothing the
	// sender could do about it.
	s.dispatchBotCommand(ctx, out)
	if out.GetContent().GetPoll() != nil {
		if err := s.attachPoll(ctx, req.ConversationId, out, senderID); err != nil {
			return nil, false, err
		}
	}
	return out, created, nil
}

// Edit updates a message's content. The caller must be allowed to edit it: the
// author always may, and a member holding CanDeleteOthers may moderate anyone
// else's. Text messages stay text; media messages may only change the caption
// (the file reference is immutable).
//
// The message is loaded before the permission is decided, because the decision
// depends on who sent it. Both reads are member-gated, so a non-member cannot
// use the difference in error to probe for a message's existence.
func (s *Service) Edit(ctx context.Context, senderID, chatID, msgID string, newContent *rpc.MessageContent) (*rpc.Message, error) {
	return s.edit(ctx, senderID, chatID, msgID, newContent, false)
}

// EditOwn is Edit restricted to the caller's own messages.
//
// It exists for bots. CanEdit is CanDelete, which includes can_delete_others, so
// handing a bot token the ordinary Edit would let a bot that had been granted
// moderation rewrite any member's message -- a capability no bot has today, and
// one that a bot cannot be given by accident since it follows from a permission
// meant for human moderators. A button tap only ever needs to rewrite the
// message the button is attached to, which is the bot's own, so the narrow rule
// covers the feature and grants nothing beyond it.
//
// The ownership test is on the stored row rather than on a permission set: it
// does not vary with the bot's role, so a bot cannot edit its way out of this by
// being promoted, and it fails identically in a direct chat and a channel.
func (s *Service) EditOwn(ctx context.Context, senderID, chatID, msgID string, newContent *rpc.MessageContent) (*rpc.Message, error) {
	return s.edit(ctx, senderID, chatID, msgID, newContent, true)
}

func (s *Service) edit(ctx context.Context, senderID, chatID, msgID string, newContent *rpc.MessageContent, ownOnly bool) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	set, err := s.authorize(ctx, senderID, chatID, "")
	if err != nil {
		return nil, err
	}
	row, err := s.load(ctx, chatID, msgID)
	if err != nil {
		return nil, err
	}
	if ownOnly {
		// Compared directly rather than through CanEdit, so a moderator bot still
		// cannot reach anyone else's message on this path.
		if row.SenderID != senderID {
			return nil, fmt.Errorf("%w: cannot edit a message this sender did not write", ErrForbidden)
		}
	} else if !set.CanEdit(senderID, row.SenderID) {
		return nil, fmt.Errorf("%w: cannot edit this message", ErrForbidden)
	}
	contentBytes, err := s.resolveContentForRow(ctx, senderID, row, newContent)
	if err != nil {
		return nil, err
	}
	updated, err := s.db.EditMessage(ctx, chatID, msgID, contentBytes)
	if err != nil {
		return nil, err
	}
	out := Proto(updated)
	if err := s.stampIfPinned(ctx, chatID, out); err != nil {
		return nil, err
	}
	if err := s.attachReactions(ctx, chatID, out, senderID); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteForEveryone tombstones a message. As with Edit, the author may always
// delete their own, and a member holding CanDeleteOthers may remove anyone's.
func (s *Service) DeleteForEveryone(ctx context.Context, senderID, chatID, msgID string) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	set, err := s.authorize(ctx, senderID, chatID, "")
	if err != nil {
		return nil, err
	}
	row, err := s.load(ctx, chatID, msgID)
	if err != nil {
		return nil, err
	}
	if !set.CanDelete(senderID, row.SenderID) {
		return nil, fmt.Errorf("%w: cannot delete this message", ErrForbidden)
	}
	deleted, err := s.db.SoftDeleteMessage(ctx, chatID, msgID)
	if err != nil {
		return nil, err
	}
	// Deleting the pinned message clears the conversation pin (single-pin
	// policy). The caller broadcasts the unpin via the MessagePinned event.
	if _, err := s.db.ClearPinIfMessage(ctx, chatID, msgID); err != nil {
		return nil, err
	}
	// The subject is the message, not the chat: the question this row answers is
	// "who removed that message, and whose was it", and the original sender is
	// the part that is not recoverable from the (now tombstoned) message itself.
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      senderID,
		Action:     audit.ActionMessageDeleteForEveryone,
		TargetKind: audit.TargetMessage,
		TargetID:   msgID,
		Detail: map[string]any{
			"conversation_id": chatID,
			"message_sender":  row.SenderID,
			// False means the author deleted their own, which is ordinary and
			// reads very differently from a moderator action in the same log.
			"moderated": senderID != row.SenderID,
		},
	})
	return Proto(deleted), nil
}

// load reads a message for mutation. A tombstoned message reads as missing, so
// a delete of an already-deleted message is indistinguishable from a delete of
// one that never existed.
func (s *Service) load(ctx context.Context, chatID, msgID string) (*store.MessageRow, error) {
	row, err := s.db.MessageByID(ctx, chatID, msgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.DeletedAt != nil {
		return nil, ErrNotFound
	}
	return row, nil
}

// MarkRead raises the caller's read watermark, returning the effective seq.
func (s *Service) MarkRead(ctx context.Context, userID, chatID string, seq int64) (int64, error) {
	if err := s.requireMember(ctx, userID, chatID); err != nil {
		return 0, err
	}
	return s.db.MarkRead(ctx, chatID, userID, seq)
}

// MarkDelivered raises the caller's delivery watermark.
func (s *Service) MarkDelivered(ctx context.Context, userID, chatID string, seq int64) (int64, error) {
	if err := s.requireMember(ctx, userID, chatID); err != nil {
		return 0, err
	}
	return s.db.MarkDelivered(ctx, chatID, userID, seq)
}

// PeerWatermarks returns the highest (delivered, read) seq reached by anyone
// other than the observer, so a freshly opened conversation can render the
// correct per-message receipt ticks instead of resetting every historical
// message to "sent" until a new receipt arrives.
func (s *Service) PeerWatermarks(ctx context.Context, chatID, observer string) (uint64, uint64, error) {
	if err := s.requireMember(ctx, observer, chatID); err != nil {
		return 0, 0, err
	}
	delivered, read, err := s.db.PeerReadState(ctx, chatID, observer)
	if err != nil {
		return 0, 0, err
	}
	if delivered < 0 {
		delivered = 0
	}
	if read < 0 {
		read = 0
	}
	return uint64(delivered), uint64(read), nil
}

const maxEmojiLen = 16

// React sets (replace) or removes the caller's reaction on a message. With
// remove=false, emoji must be non-empty and replaces any prior reaction of
// the caller; with remove=true the caller's reaction is cleared regardless of
// emoji. The returned message carries the updated per-observer summary.
func (s *Service) React(ctx context.Context, userID, chatID, msgID, emoji string, remove bool) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	if len([]rune(emoji)) > maxEmojiLen {
		return nil, fmt.Errorf("%w: emoji too long", ErrInvalid)
	}
	if err := s.requireMember(ctx, userID, chatID); err != nil {
		return nil, err
	}
	row, err := s.db.MessageByID(ctx, chatID, msgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if !remove {
		if emoji == "" {
			return nil, fmt.Errorf("%w: emoji required", ErrInvalid)
		}
		if err := s.db.SetReaction(ctx, chatID, msgID, userID, emoji); err != nil {
			return nil, err
		}
	} else if err := s.db.ClearReaction(ctx, chatID, msgID, userID); err != nil {
		return nil, err
	}
	out := Proto(row)
	if err := s.stampIfPinned(ctx, chatID, out); err != nil {
		return nil, err
	}
	if err := s.attachReactions(ctx, chatID, out, userID); err != nil {
		return nil, err
	}
	return out, nil
}

// Vote casts, moves, or withdraws the caller's vote on a poll message. The
// poll must exist in the chat, not be deleted and not be closed. optionID is
// 1-based; remove=true withdraws. The returned Poll carries per-observer mine
// for the voter (broadcast consumers strip it).
func (s *Service) Vote(ctx context.Context, userID, chatID, msgID string, optionID uint32, remove bool) (*rpc.Poll, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	if err := s.requireMember(ctx, userID, chatID); err != nil {
		return nil, err
	}
	row, err := s.db.MessageByID(ctx, chatID, msgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if row.Kind != "poll" {
		return nil, fmt.Errorf("%w: not a poll", ErrInvalid)
	}
	poll := pollFromContent(row.Content)
	if poll == nil {
		return nil, fmt.Errorf("%w: malformed poll content", ErrInvalid)
	}
	if poll.GetClosed() {
		return nil, fmt.Errorf("%w: poll is closed", ErrInvalid)
	}
	if !remove {
		if optionID == 0 || uint64(optionID) > uint64(len(poll.GetOptions())) {
			return nil, fmt.Errorf("%w: invalid poll option", ErrInvalid)
		}
		if err := s.db.UpsertPollVote(ctx, chatID, msgID, userID, optionID); err != nil {
			return nil, err
		}
	} else if err := s.db.ClearPollVote(ctx, chatID, msgID, userID); err != nil {
		return nil, err
	}
	return s.projectPolicy(ctx, chatID, msgID, poll, userID)
}

// projectPolicy attaches authoritative vote totals onto a stored poll base for
// one observer. Anonymous polls never carry mine, matching the wire contract.
func (s *Service) projectPolicy(ctx context.Context, chatID, msgID string, base *rpc.Poll, observer string) (*rpc.Poll, error) {
	votes, err := s.db.PollVotesForMessages(ctx, chatID, []string{msgID}, observer)
	if err != nil {
		return nil, err
	}
	return projectPollVotes(base, votes[msgID]), nil
}

// ClosePollMessage freezes the poll: further votes are rejected. The caller
// must be the poll creator (ErrNotOwned otherwise). Returns the closed poll
// snapshot with counts.
func (s *Service) ClosePollMessage(ctx context.Context, userID, chatID, msgID string) (*rpc.Poll, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	if err := s.requireMember(ctx, userID, chatID); err != nil {
		return nil, err
	}
	row, err := s.db.MessageByID(ctx, chatID, msgID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if row.DeletedAt != nil {
		return nil, ErrNotFound
	}
	if row.Kind != "poll" {
		return nil, fmt.Errorf("%w: not a poll", ErrInvalid)
	}
	if row.SenderID != userID {
		return nil, ErrNotOwned
	}
	if err := s.db.ClosePoll(ctx, chatID, msgID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	closed, err := s.db.MessageByID(ctx, chatID, msgID)
	if err != nil {
		return nil, err
	}
	base := pollFromContent(closed.Content)
	if base == nil {
		return nil, fmt.Errorf("%w: malformed poll content", ErrInvalid)
	}
	return s.projectPolicy(ctx, chatID, msgID, base, userID)
}

// attachPoll hydrates poll totals onto a single converted message (poll rows
// only; other kinds are untouched). Used by the send/forward/pin hydration
// paths that skip toProtoList.
func (s *Service) attachPoll(ctx context.Context, chatID string, m *rpc.Message, observer string) error {
	base := m.GetContent().GetPoll().GetPoll()
	if base == nil {
		return nil
	}
	p, err := s.projectPolicy(ctx, chatID, m.GetId(), base, observer)
	if err != nil {
		return err
	}
	m.Content = withPollContent(m.GetContent(), p)
	return nil
}

// attachPolls fires one bulk aggregate for every poll row in a converted list,
// mirroring the reactions batch (no N+1).
func (s *Service) attachPolls(ctx context.Context, chatID string, msgs []*rpc.Message, rows []store.MessageRow, observer string) error {
	ids := make([]string, 0, len(rows))
	byID := make(map[string]*rpc.Message, len(msgs))
	for i := range rows {
		if rows[i].Kind != "poll" {
			continue
		}
		ids = append(ids, rows[i].ID)
		byID[rows[i].ID] = msgs[i]
	}
	if len(ids) == 0 {
		return nil
	}
	votes, err := s.db.PollVotesForMessages(ctx, chatID, ids, observer)
	if err != nil {
		return err
	}
	for id, m := range byID {
		base := m.GetContent().GetPoll().GetPoll()
		if base == nil {
			continue
		}
		m.Content = withPollContent(m.GetContent(), projectPollVotes(base, votes[id]))
	}
	return nil
}

// projectPollVotes merges totals onto a poll base. Anchors: option ids from
// the stored poll; stale votes for unknown ids are ignored.
func projectPollVotes(base *rpc.Poll, votes *store.PollVotes) *rpc.Poll {
	out := &rpc.Poll{
		Question:  base.GetQuestion(),
		Closed:    base.GetClosed(),
		Anonymous: base.GetAnonymous(),
	}
	if votes == nil {
		votes = &store.PollVotes{ByOption: map[uint32]int{}}
	}
	if votes.Total > 0 {
		out.TotalVotes = uint64(votes.Total)
	}
	for _, o := range base.GetOptions() {
		count := votes.ByOption[o.GetId()]
		opt := &rpc.PollOption{Text: o.GetText(), Id: o.GetId(), Votes: uint32(count), Mine: !base.GetAnonymous() && votes.Mine == o.GetId()}
		if votes.Total > 0 {
			pct := uint32(count * 100 / votes.Total)
			opt.Pct = &pct
		}
		out.Options = append(out.Options, opt)
	}
	return out
}

// withPollContent re-wraps a message's content carrying the projected poll.
func withPollContent(content *rpc.MessageContent, poll *rpc.Poll) *rpc.MessageContent {
	return &rpc.MessageContent{Type: &rpc.MessageContent_Poll{Poll: &rpc.PollContent{Poll: poll}}}
}

// pollFromContent parses the poll payload out of a message row's jsonb.
func pollFromContent(content []byte) *rpc.Poll {
	if len(content) == 0 {
		return nil
	}
	var parsed rpc.MessageContent
	if err := protojson.Unmarshal(content, &parsed); err != nil {
		return nil
	}
	return parsed.GetPoll().GetPoll()
}

// List paginates backwards (newest first) from beforeSeq, hydrating reactions
// for the observer.
func (s *Service) List(ctx context.Context, chatID string, beforeSeq int64, limit int, observer string) ([]*rpc.Message, uint64, error) {
	watermark, err := s.db.ConversationLastSeq(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.ListMessagesBefore(ctx, chatID, beforeSeq, limit)
	if err != nil {
		return nil, 0, err
	}
	out, err := s.toProtoList(ctx, chatID, rows, observer)
	if err != nil {
		return nil, 0, err
	}
	return out, uint64(watermark), nil
}

// Difference returns every message strictly after afterSeq, ascending, with
// reactions hydrated for the observer.
func (s *Service) Difference(ctx context.Context, chatID string, afterSeq int64, limit int, observer string) ([]*rpc.Message, uint64, error) {
	watermark, err := s.db.ConversationLastSeq(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.ListMessagesAfter(ctx, chatID, afterSeq, limit)
	if err != nil {
		return nil, 0, err
	}
	out, err := s.toProtoList(ctx, chatID, rows, observer)
	if err != nil {
		return nil, 0, err
	}
	return out, uint64(watermark), nil
}

// Search runs a per-chat full-text query over message bodies and captions,
// newest first, paginated backwards via beforeSeq. The observer param
// hydrates per-observer data (own reactions). It is the same contract as
// List, so the client wires search results through the identical hydration
// path that difference-sync already uses.
func (s *Service) Search(ctx context.Context, chatID, query string, beforeSeq int64, limit int, observer string) ([]*rpc.Message, uint64, error) {
	if strings.TrimSpace(query) == "" {
		return nil, 0, ErrInvalid
	}
	watermark, err := s.db.ConversationLastSeq(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	ok, err := s.db.IsMember(ctx, observer, chatID)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, ErrNotFound
	}
	rows, err := s.db.SearchMessages(ctx, chatID, query, beforeSeq, limit)
	if err != nil {
		return nil, 0, err
	}
	out, err := s.toProtoList(ctx, chatID, rows, observer)
	if err != nil {
		return nil, 0, err
	}
	return out, uint64(watermark), nil
}

// GlobalSearch runs a cross-chat full-text query for the observer, newest
// first. Membership gating happens inside the store query. kind restricts to
// "text", "media" or "file" rows ("" = any); beforeTS/beforeID paginate
// backwards past the given (created_at, id) cursor. Hits are the same wire
// Messages as List, carrying their own conversation_id so the client can jump.
func (s *Service) GlobalSearch(ctx context.Context, query, kind string, beforeTS int64, beforeID string, limit int, observer string) ([]*rpc.Message, error) {
	if strings.TrimSpace(query) == "" {
		return nil, ErrInvalid
	}
	rows, err := s.db.SearchMessagesGlobal(ctx, observer, query, kind, beforeTS, beforeID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]*rpc.Message, 0, len(rows))
	for i := range rows {
		m := Proto(&rows[i])
		m.Reactions = nil
		out = append(out, m)
	}
	return out, nil
}

// the row kind ("text", "media", "file"). Media references are resolved
// through the file resolver so stored metadata is authoritative.
func (s *Service) resolveContent(ctx context.Context, ownerID string, c *rpc.MessageContent) ([]byte, string, error) {
	switch t := c.GetType().(type) {
	case *rpc.MessageContent_Text:
		return marshalContent(c)
	case *rpc.MessageContent_Media:
		fileID, err := mediaFileID(t.Media)
		if err != nil {
			return nil, "", err
		}
		file, err := s.files.Resolve(ctx, ownerID, fileID)
		if err != nil {
			return nil, "", fmt.Errorf("%w: media file unavailable", ErrNotFound)
		}
		return marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Media{
			Media: &rpc.MediaContent{File: file, Caption: t.Media.GetCaption()},
		}})
	case *rpc.MessageContent_Voice:
		voice := t.Voice
		file, err := s.attachmentFile(ctx, ownerID, fileRefOf(voice.GetFile()))
		if err != nil {
			return nil, "", err
		}
		return marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Voice{
			Voice: &rpc.VoiceContent{File: file, DurationMs: voice.GetDurationMs()},
		}})
	case *rpc.MessageContent_Video:
		video := t.Video
		file, err := s.attachmentFile(ctx, ownerID, fileRefOf(video.GetFile()))
		if err != nil {
			return nil, "", err
		}
		return marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Video{
			Video: &rpc.VideoContent{File: file, DurationMs: video.GetDurationMs()},
		}})
	case *rpc.MessageContent_Sticker:
		sticker := t.Sticker
		file, err := s.attachmentFile(ctx, ownerID, fileRefOf(sticker.GetFile()))
		if err != nil {
			return nil, "", err
		}
		return marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Sticker{
			Sticker: &rpc.StickerContent{File: file, Emoji: sticker.GetEmoji()},
		}})
	case *rpc.MessageContent_Gif:
		// Resolved through the files service like every other attachment, so the
		// stored row carries the server's authoritative metadata and the sender's
		// claim of ownership is checked. The still frame is not named here: it
		// rides on File.thumbnail_file_id, linked with the same call video uses.
		file, err := s.attachmentFile(ctx, ownerID, fileRefOf(t.Gif.GetFile()))
		if err != nil {
			return nil, "", err
		}
		// The MIME on that row was sniffed from the bytes at upload rather than
		// taken from the sender, so this is the check that keeps the gif arm
		// honest. Without it a client can relabel any photo or video as a GIF and
		// the only symptom is a "GIF" in the picker that never animates -- which is
		// indistinguishable from a broken picker.
		if !strings.HasPrefix(file.GetMime(), "image/gif") {
			return nil, "", fmt.Errorf("%w: a gif message needs an image/gif file", ErrInvalid)
		}
		return marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Gif{
			Gif: &rpc.GifContent{File: file},
		}})
	case *rpc.MessageContent_Location:
		// No file to resolve: a location is three scalars and an optional label,
		// so there is no ownership to check and no store round trip to make. The
		// validation that matters -- latitude and longitude in range, and the
		// name bounded by maxLocationNameLen -- lives in marshalContent.
		//
		// This arm used to be missing, and the omission was invisible rather than
		// loud: a location fell through to default and was refused as "empty
		// content", a message that describes the failure as a malformed payload
		// rather than an unsupported one. marshalContent has always handled the
		// case correctly, so the client shipped a LocationBubble, a sendLocation
		// realtime helper and a "location" outbox kind against an endpoint that
		// could not accept any of them.
		return marshalContent(c)
	case *rpc.MessageContent_InlineKeyboard:
		// No file to resolve: a button carries a label and an opaque payload, so
		// there is no ownership to check. The validation that matters (row and
		// label sizes, required callback_data) lives in sanitizeInlineKeyboard.
		return marshalContent(c)
	case *rpc.MessageContent_Contact:
		if _, err := uuid.Parse(t.Contact.GetUserId()); err != nil {
			return nil, "", fmt.Errorf("%w: malformed contact user_id", ErrInvalid)
		}
		user, err := s.db.GetUserByID(ctx, t.Contact.GetUserId())
		if err != nil {
			return nil, "", fmt.Errorf("%w: contact does not exist", ErrInvalid)
		}
		ok, err := s.db.HasDirectChat(ctx, ownerID, user.ID)
		if err != nil {
			return nil, "", err
		}
		if !ok {
			return nil, "", fmt.Errorf("%w: not a contact", ErrInvalid)
		}
		return marshalContent(c)
	case *rpc.MessageContent_Poll:
		return marshalContent(c)
	default:
		// Two different failures land here, and reporting both as "empty content"
		// is what let the missing Location arm read as a malformed payload rather
		// than a missing feature. An absent oneof is genuinely empty. A oneof
		// carrying a case this build has no arm for also leaves GetType nil, but
		// the bytes survive as unknown fields -- the gateway decodes binary, which
		// preserves them, so that is the only thing that tells the two apart.
		if len(c.ProtoReflect().GetUnknown()) > 0 {
			return nil, "", fmt.Errorf("%w: unsupported content kind", ErrInvalid)
		}
		return nil, "", fmt.Errorf("%w: empty content", ErrInvalid)
	}
}

// fileRefOf extracts the file id from a wire File, tolerating nils. Callers
// resolve it through the authoritative files service (ownership validated).
func fileRefOf(f *rpc.File) string {
	if f == nil {
		return ""
	}
	return f.GetId()
}

// attachmentFile resolves an owned attachment reference through the
// authoritative file service (the caller must own it and it must be a valid
// attachment). Named for the class of caller rather than the first one: voice,
// sticker and video clips all route through here.
func (s *Service) attachmentFile(ctx context.Context, ownerID, fileID string) (*rpc.File, error) {
	f, err := s.files.Resolve(ctx, ownerID, fileID)
	if err != nil {
		return nil, fmt.Errorf("%w: media file unavailable", ErrNotFound)
	}
	return f, nil
}

// resolveContentForRow validates an Edit against the stored message: the
// content case must match and media file references cannot change.
func (s *Service) resolveContentForRow(ctx context.Context, ownerID string, row *store.MessageRow, c *rpc.MessageContent) ([]byte, error) {
	switch row.Kind {
	case "text":
		// Both the plain text arm and the inline keyboard arm, because a keyboard
		// is stored as kind "text" -- that is the whole point of giving it no
		// MessageKind. Matching on the stored kind alone would refuse to edit a
		// bot's keyboard at all, and the refusal would read as a server that does
		// not support editing buttons rather than as a content mismatch.
		//
		// Converting between the two is allowed in both directions on purpose: a
		// keyboard dropped back to plain text is how a bot takes its buttons away
		// once they have served their purpose, and the alternative is an
		// unrepresentable state a bot can never leave.
		switch c.GetType().(type) {
		case *rpc.MessageContent_Text, *rpc.MessageContent_InlineKeyboard:
		default:
			return nil, fmt.Errorf("%w: a text message can only be edited as text or a keyboard", ErrInvalid)
		}
		b, _, err := marshalContent(c)
		return b, err
	case "media", "file":
		t, ok := c.GetType().(*rpc.MessageContent_Media)
		if !ok {
			return nil, fmt.Errorf("%w: a media message can only be edited as media", ErrInvalid)
		}
		fileID, err := mediaFileID(t.Media)
		if err != nil {
			return nil, err
		}
		existing := mediaFromBytes(row.Content)
		if existing == nil || existing.GetFile().GetId() != fileID {
			return nil, fmt.Errorf("%w: media file reference cannot change", ErrInvalid)
		}
		file, err := s.files.Resolve(ctx, ownerID, fileID)
		if err != nil {
			return nil, fmt.Errorf("%w: media file unavailable", ErrNotFound)
		}
		b, _, err := marshalContent(&rpc.MessageContent{Type: &rpc.MessageContent_Media{
			Media: &rpc.MediaContent{File: file, Caption: t.Media.GetCaption()},
		}})
		return b, err
	default:
		return nil, fmt.Errorf("%w: unsupported stored message kind", ErrInvalid)
	}
}

// mediaFileID extracts and syntactically checks the file id of a media content.
func mediaFileID(media *rpc.MediaContent) (string, error) {
	if media == nil || media.GetFile() == nil || media.GetFile().GetId() == "" {
		return "", fmt.Errorf("%w: media file required", ErrInvalid)
	}
	if _, err := uuid.Parse(media.GetFile().GetId()); err != nil {
		return "", fmt.Errorf("%w: malformed file id", ErrInvalid)
	}
	return media.GetFile().GetId(), nil
}

// mediaFromBytes pulls the media variant out of stored jsonb, if present.
func mediaFromBytes(content []byte) *rpc.MediaContent {
	var parsed rpc.MessageContent
	if err := protojson.Unmarshal(content, &parsed); err != nil {
		return nil
	}
	return parsed.GetMedia()
}

// marshalContent validates a fully-resolved content and returns its jsonb
// payload plus the row kind. It is pure (no DB) so it is unit-testable.
func marshalContent(c *rpc.MessageContent) ([]byte, string, error) {
	if c == nil {
		return nil, "", fmt.Errorf("%w: empty content", ErrInvalid)
	}
	switch t := c.GetType().(type) {
	case *rpc.MessageContent_Text:
		text := t.Text
		if text == nil || text.GetText() == "" {
			return nil, "", fmt.Errorf("%w: text required", ErrInvalid)
		}
		if len(text.GetText()) > maxTextLen {
			return nil, "", fmt.Errorf("%w: text too long", ErrInvalid)
		}
		if err := validateTextEntities(text); err != nil {
			return nil, "", err
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Text{Text: text},
		})
		return b, "text", err
	case *rpc.MessageContent_Media:
		media := t.Media
		if media == nil || media.GetFile() == nil || media.GetFile().GetId() == "" {
			return nil, "", fmt.Errorf("%w: media file required", ErrInvalid)
		}
		if len(media.GetCaption()) > maxCaptionLen {
			return nil, "", fmt.Errorf("%w: caption too long", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Media{Media: media},
		})
		if err != nil {
			return nil, "", err
		}
		kind := "file"
		if media.GetFile().GetKind() == rpc.MediaKind_MEDIA_KIND_PHOTO {
			kind = "media"
		}
		return b, kind, nil
	case *rpc.MessageContent_Voice:
		voice := t.Voice
		if voice == nil || voice.GetFile() == nil || voice.GetFile().GetId() == "" {
			return nil, "", fmt.Errorf("%w: voice file required", ErrInvalid)
		}
		if voice.GetDurationMs() == 0 {
			return nil, "", fmt.Errorf("%w: voice duration required", ErrInvalid)
		}
		if voice.GetDurationMs() > maxVoiceDurationMs {
			return nil, "", fmt.Errorf("%w: voice message too long", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Voice{Voice: voice},
		})
		return b, "voice", err
	case *rpc.MessageContent_Video:
		video := t.Video
		if video == nil || video.GetFile() == nil || video.GetFile().GetId() == "" {
			return nil, "", fmt.Errorf("%w: video file required", ErrInvalid)
		}
		if video.GetDurationMs() == 0 {
			return nil, "", fmt.Errorf("%w: video duration required", ErrInvalid)
		}
		if video.GetDurationMs() > maxVideoDurationMs {
			return nil, "", fmt.Errorf("%w: video message too long", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Video{Video: video},
		})
		return b, "video", err
	case *rpc.MessageContent_Sticker:
		sticker := t.Sticker
		if sticker == nil || sticker.GetFile() == nil || sticker.GetFile().GetId() == "" {
			return nil, "", fmt.Errorf("%w: sticker file required", ErrInvalid)
		}
		if len([]rune(sticker.GetEmoji())) > maxEmojiLen {
			return nil, "", fmt.Errorf("%w: sticker emoji too long", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Sticker{Sticker: sticker},
		})
		return b, "sticker", err
	case *rpc.MessageContent_Location:
		loc := t.Location
		if loc == nil {
			return nil, "", fmt.Errorf("%w: location required", ErrInvalid)
		}
		if lat, lng := loc.GetLatitude(), loc.GetLongitude(); lat < -90 || lat > 90 || lng < -180 || lng > 180 {
			return nil, "", fmt.Errorf("%w: location out of range", ErrInvalid)
		}
		if len([]rune(loc.GetName())) > maxLocationNameLen {
			return nil, "", fmt.Errorf("%w: location name too long", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Location{Location: loc},
		})
		return b, "location", err
	case *rpc.MessageContent_Contact:
		contact := t.Contact
		if contact == nil || contact.GetUserId() == "" {
			return nil, "", fmt.Errorf("%w: contact user required", ErrInvalid)
		}
		if _, err := uuid.Parse(contact.GetUserId()); err != nil {
			return nil, "", fmt.Errorf("%w: malformed contact user_id", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Contact{Contact: contact},
		})
		return b, "contact", err
	case *rpc.MessageContent_Poll:
		poll, err := sanitizePoll(t.Poll)
		if err != nil {
			return nil, "", err
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Poll{Poll: &rpc.PollContent{Poll: poll}},
		})
		return b, "poll", err
	case *rpc.MessageContent_Gif:
		gif := t.Gif
		if gif == nil || gif.GetFile() == nil || gif.GetFile().GetId() == "" {
			return nil, "", fmt.Errorf("%w: gif file required", ErrInvalid)
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_Gif{Gif: gif},
		})
		return b, "gif", err
	case *rpc.MessageContent_InlineKeyboard:
		kb, err := sanitizeInlineKeyboard(t.InlineKeyboard)
		if err != nil {
			return nil, "", err
		}
		b, err := protojson.MarshalOptions{}.Marshal(&rpc.MessageContent{
			Type: &rpc.MessageContent_InlineKeyboard{InlineKeyboard: kb},
		})
		// Deliberately "text": an inline keyboard is a text bubble with buttons
		// under it, and a new MESSAGE_KIND would have every existing client
		// render it as unknown content until it shipped an update.
		return b, "text", err
	default:
		return nil, "", fmt.Errorf("%w: unsupported content", ErrInvalid)
	}
}

// sanitizeInlineKeyboard validates a bot's keyboard and normalizes it for
// storage. It returns a rebuilt copy rather than the input, so a caller cannot
// smuggle an unbounded payload past the checks by aliasing the message.
func sanitizeInlineKeyboard(in *rpc.InlineKeyboardContent) (*rpc.InlineKeyboardContent, error) {
	if in == nil {
		return nil, fmt.Errorf("%w: inline keyboard required", ErrInvalid)
	}
	// The text is validated by the same text path as any other message, so a
	// keyboard cannot be a way around maxTextLen.
	text := in.GetText()
	if text == nil || strings.TrimSpace(text.GetText()) == "" {
		return nil, fmt.Errorf("%w: inline keyboard text required", ErrInvalid)
	}
	if len(text.GetText()) > maxTextLen {
		return nil, fmt.Errorf("%w: inline keyboard text too long", ErrInvalid)
	}
	if err := validateTextEntities(text); err != nil {
		return nil, err
	}

	rows := in.GetInlineKeyboard()
	if len(rows) < minKeyboardRows || len(rows) > maxKeyboardRows {
		return nil, fmt.Errorf("%w: inline keyboard needs %d-%d rows", ErrInvalid, minKeyboardRows, maxKeyboardRows)
	}
	out := make([]*rpc.KeyboardRow, 0, len(rows))
	for i, row := range rows {
		// An empty row renders as a gap with nothing in it. Rejecting it is
		// better than dropping it silently, which would leave the bot's own
		// layout subtly different from what it asked for.
		if row == nil || len(row.GetButtons()) == 0 {
			return nil, fmt.Errorf("%w: inline keyboard row %d has no buttons", ErrInvalid, i)
		}
		if len(row.GetButtons()) > maxButtonsPerRow {
			return nil, fmt.Errorf("%w: inline keyboard row %d has more than %d buttons", ErrInvalid, i, maxButtonsPerRow)
		}
		btns := make([]*rpc.KeyboardButton, 0, len(row.GetButtons()))
		for j, btn := range row.GetButtons() {
			if btn == nil {
				return nil, fmt.Errorf("%w: inline keyboard row %d button %d is empty", ErrInvalid, i, j)
			}
			label := strings.TrimSpace(btn.GetText())
			if label == "" {
				return nil, fmt.Errorf("%w: inline keyboard row %d button %d has no label", ErrInvalid, i, j)
			}
			// Runes, not bytes: the bound is about how much a human has to read
			// on a phone, and a 64-rune limit must not become a 21-character one
			// for labels in a non-Latin script.
			if len([]rune(label)) > maxButtonLabelLen {
				return nil, fmt.Errorf("%w: inline keyboard button label too long", ErrInvalid)
			}
			// callback_data is opaque to Bloom but is echoed back to the bot on
			// press, so it is bounded and required: a button that returns nothing
			// is a button that cannot be told apart from a broken one.
			data := btn.GetCallbackData()
			if data == "" {
				return nil, fmt.Errorf("%w: inline keyboard button %d has no callback_data", ErrInvalid, j)
			}
			if len(data) > maxCallbackDataLen {
				return nil, fmt.Errorf("%w: inline keyboard callback_data too long", ErrInvalid)
			}
			btns = append(btns, &rpc.KeyboardButton{Text: label, CallbackData: data})
		}
		out = append(out, &rpc.KeyboardRow{Buttons: btns})
	}
	return &rpc.InlineKeyboardContent{Text: text, InlineKeyboard: out}, nil
}

// sanitizePoll validates a poll payload and normalizes it for storage. Vote
// counts are never stored on the message — they are derived from poll_votes
// and projected per-read — so any client-sent votes/mine/pct are stripped and
// option ids are renumbered positionally (1-based, stable).
func sanitizePoll(in *rpc.PollContent) (*rpc.Poll, error) {
	if in == nil || in.GetPoll() == nil {
		return nil, fmt.Errorf("%w: poll required", ErrInvalid)
	}
	p := in.GetPoll()
	question := strings.TrimSpace(p.GetQuestion())
	if question == "" {
		return nil, fmt.Errorf("%w: poll question required", ErrInvalid)
	}
	if len([]rune(question)) > maxPollQuestionLen {
		return nil, fmt.Errorf("%w: poll question too long", ErrInvalid)
	}
	opts := p.GetOptions()
	if len(opts) < minPollOptions || len(opts) > maxPollOptions {
		return nil, fmt.Errorf("%w: poll needs %d-%d options", ErrInvalid, minPollOptions, maxPollOptions)
	}
	out := make([]*rpc.PollOption, 0, len(opts))
	for i, o := range opts {
		text := strings.TrimSpace(o.GetText())
		if text == "" {
			return nil, fmt.Errorf("%w: poll option required", ErrInvalid)
		}
		if len([]rune(text)) > maxPollOptionLen {
			return nil, fmt.Errorf("%w: poll option too long", ErrInvalid)
		}
		out = append(out, &rpc.PollOption{Text: text, Id: uint32(i + 1)})
	}
	return &rpc.Poll{
		Question:  question,
		Options:   out,
		Closed:    false,
		Anonymous: p.GetAnonymous(),
	}, nil
}

// validateTextEntities checks that every text-formatting entity lies inside the
// text payload. Offsets and lengths are byte-based (matching the protojson wire
// form and Go's len()), each span must be non-empty, and only known entity
// types are accepted.
func validateTextEntities(text *rpc.TextContent) error {
	entities := text.GetEntities()
	if len(entities) > maxTextEntities {
		return fmt.Errorf("%w: too many entities", ErrInvalid)
	}
	n := len(text.GetText())
	for _, e := range entities {
		if e == nil {
			continue
		}
		switch e.GetType() {
		case rpc.EntityType_ENTITY_TYPE_BOLD, rpc.EntityType_ENTITY_TYPE_ITALIC,
			rpc.EntityType_ENTITY_TYPE_MENTION, rpc.EntityType_ENTITY_TYPE_PRE:
		case rpc.EntityType_ENTITY_TYPE_URL:
			// A URL entity renders as an anchor in every client, so the covered
			// span must only ever point at an http(s) target. Accepting a
			// javascript:/data:/file: span here would hand the message content a
			// clickable script; the renderer re-checks on display, but the write
			// path is where it is cheaply refused for everyone.
			if e.GetLength() == 0 || !safeURLEntity(text.GetText()[e.GetOffset():e.GetOffset()+e.GetLength()]) {
				return fmt.Errorf("%w: url entity has a disallowed scheme", ErrInvalid)
			}
		default:
			return fmt.Errorf("%w: unknown entity type", ErrInvalid)
		}
		if e.GetLength() == 0 || uint64(e.GetOffset())+uint64(e.GetLength()) > uint64(n) {
			return fmt.Errorf("%w: text entity out of bounds", ErrInvalid)
		}
	}
	return nil
}

// safeURLEntity reports whether a URL-entity span is an http(s) link. The span
// is the exact text a client will turn into an <a href>, and scheme matching
// (including the whitespace-free tail the entity may not cover) is all that
// matters; anything else must not become clickable.
func safeURLEntity(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "http" || scheme == "https"
}

// storedKinds is every value the messages.kind column actually holds: the
// strings marshalContent returns, plus the "" default that resolves to "text".
//
// It exists so the set is written down once. Adding a kind to the content oneof
// without adding it here is caught by TestKindFromRowCoversStoredKinds; having
// it stored but not filterable over HTTP is caught by the httpserver package's
// TestSearchKindsCoversEveryStoredKind. That second gap is real: migration 0021
// added the GIF filename leaf to search_tsv, so GIFs became searchable by name
// while GET /v1/search/messages still answered kind=gif with a 400, and no
// test noticed because every search test calls the service directly and never
// traverses the handler that validates the parameter.
var storedKinds = []string{
	"text", "media", "file", "voice", "video",
	"sticker", "gif", "location", "contact", "poll",
}

// StoredMessageKinds returns the values held in the messages.kind column.
func StoredMessageKinds() []string {
	out := make([]string, len(storedKinds))
	copy(out, storedKinds)
	return out
}

// kindFromRow maps the stored messages.kind to the wire MessageKind. Unknown
// rows degrade to TEXT so pre-media data keeps rendering as before.
func kindFromRow(kind string) rpc.MessageKind {
	switch kind {
	case "media":
		return rpc.MessageKind_MESSAGE_KIND_MEDIA
	case "file":
		return rpc.MessageKind_MESSAGE_KIND_FILE
	case "voice":
		return rpc.MessageKind_MESSAGE_KIND_VOICE
	case "video":
		return rpc.MessageKind_MESSAGE_KIND_VIDEO
	case "sticker":
		return rpc.MessageKind_MESSAGE_KIND_STICKER
	case "gif":
		// 5 was reserved in the first draft and never sent, so filling the gap
		// costs nothing on the wire. Without this case a stored GIF row would
		// fall through to the default and be reported as a text message, so the
		// client would render a GIF bubble as an empty text bubble.
		return rpc.MessageKind_MESSAGE_KIND_GIF
	case "location":
		return rpc.MessageKind_MESSAGE_KIND_LOCATION
	case "contact":
		return rpc.MessageKind_MESSAGE_KIND_CONTACT
	case "poll":
		return rpc.MessageKind_MESSAGE_KIND_POLL
	default:
		return rpc.MessageKind_MESSAGE_KIND_TEXT
	}
}

// attachReactions merges the per-observer reaction summary onto a single
// converted message.
func (s *Service) attachReactions(ctx context.Context, chatID string, m *rpc.Message, observer string) error {
	reacts, err := s.db.ReactionsForMessage(ctx, chatID, m.GetId(), observer)
	if err != nil {
		return err
	}
	m.Reactions = reactionsToProto(reacts)
	return nil
}

// listPin loads the conversation's pin once for a list, tolerating "none".
func listPin(ctx context.Context, db *store.DB, chatID string) (*store.Pin, error) {
	pin, err := db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return pin, err
}

// toProtoList converts rows to wire form, hydrating reactions for the
// observer with a single batched query (no N+1).
func (s *Service) toProtoList(ctx context.Context, chatID string, rows []store.MessageRow, observer string) ([]*rpc.Message, error) {
	ids := make([]string, 0, len(rows))
	for i := range rows {
		ids = append(ids, rows[i].ID)
	}
	reacts, err := s.db.ReactionsForMessages(ctx, chatID, ids, observer)
	if err != nil {
		return nil, err
	}
	pin, err := listPin(ctx, s.db, chatID)
	if err != nil {
		return nil, err
	}
	// Reply counts resolve for the whole page in one query, alongside reactions
	// and the pin. A reply is a message in the channel tagged with the post it
	// answers, so the count is counted from those messages rather than stored on
	// the post — which is why it cannot drift, and why it is safe to recompute on
	// every read.
	replyCounts, err := store.AttachReplyCounts(ctx, s.db.Pool, chatID, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*rpc.Message, 0, len(rows))
	for i := range rows {
		m := Proto(&rows[i])
		m.Reactions = reactionsToProto(reacts[rows[i].ID])
		m.CommentCount = uint32(replyCounts[rows[i].ID])
		if pin != nil && pin.MessageID == rows[i].ID {
			stampPinned(m, pin)
		}
		out = append(out, m)
	}
	if err := s.attachPolls(ctx, chatID, out, rows, observer); err != nil {
		return nil, err
	}
	return out, nil
}

// stampPinned sets the wire pinned_at/pinned_by fields from a pin row.
func stampPinned(m *rpc.Message, pin *store.Pin) {
	at := uint64(pin.CreatedAt.UnixMilli())
	m.PinnedAt = &at
	by := pin.PinnedBy
	m.PinnedBy = &by
}

func reactionsToProto(in []store.Reaction) []*rpc.Reaction {
	if len(in) == 0 {
		return nil
	}
	out := make([]*rpc.Reaction, 0, len(in))
	for _, r := range in {
		out = append(out, &rpc.Reaction{Emoji: r.Emoji, Count: uint32(r.Count), Mine: r.Mine})
	}
	return out
}

// Proto converts a stored row to its wire form, preserving content jsonb.
func Proto(row *store.MessageRow) *rpc.Message {
	m := &rpc.Message{
		Id:              row.ID,
		ConversationId:  row.ConversationID,
		Seq:             uint64(row.Seq),
		SenderId:        row.SenderID,
		ClientMessageId: row.ClientMessageID,
		Kind:            kindFromRow(row.Kind),
		CreatedAt:       uint64(row.CreatedAt.UnixMilli()),
		ViewCount:       uint32(row.ViewCount),
	}
	if row.ReplyToSeq != nil {
		v := uint64(*row.ReplyToSeq)
		m.ReplyToSeq = &v
	}
	// thread_root_id is the reply's link to its post. It is carried explicitly
	// rather than left to a client to infer from sequence adjacency, because a
	// reply's position in the channel stream has nothing to do with which post
	// it belongs to: 40 messages can land between a post and its first reply.
	if row.ThreadRootID != nil {
		m.ThreadRootId = *row.ThreadRootID
	}
	if row.EditedAt != nil {
		v := uint64(row.EditedAt.UnixMilli())
		m.EditedAt = &v
	}
	if row.DeletedAt != nil {
		v := uint64(row.DeletedAt.UnixMilli())
		m.DeletedAt = &v
	}
	if len(row.Content) > 0 {
		var content rpc.MessageContent
		if err := protojson.Unmarshal(row.Content, &content); err == nil {
			m.Content = &content
		} else {
			// One malformed row must not fail the whole page, so this degrades
			// to an empty body rather than erroring — but it is never silent:
			// the stored bytes are unreadable, which needs investigating.
			slog.Warn("messages: message content unmarshal failed", "err", err, "message_id", row.ID)
		}
	}
	if len(row.ForwardedFrom) > 0 {
		var ref rpc.ForwardRef
		if err := protojson.Unmarshal(row.ForwardedFrom, &ref); err == nil {
			m.ForwardedFrom = &ref
		} else {
			// The message itself still renders; only the source pointer is lost.
			slog.Warn("messages: forward ref unmarshal failed", "err", err, "message_id", row.ID)
		}
	}
	return m
}

// Pin sets the conversation's pinned message. Pinning a new message replaces
// the previous pin (single-pin policy). The returned message carries the
// pinned_at/pinned_by stamp.
func (s *Service) Pin(ctx context.Context, userID, chatID, msgID string) (*rpc.Message, error) {
	if _, err := uuid.Parse(msgID); err != nil {
		return nil, fmt.Errorf("%w: malformed message_id", ErrInvalid)
	}
	if _, err := s.authorize(ctx, userID, chatID, perms.CanPinMessages); err != nil {
		return nil, err
	}
	row, err := s.load(ctx, chatID, msgID)
	if err != nil {
		return nil, err
	}
	pin, err := s.db.SetPin(ctx, chatID, msgID, userID)
	if err != nil {
		return nil, err
	}
	out := Proto(row)
	stampPinned(out, pin)
	return out, nil
}

// Unpin clears the conversation's pinned message.
func (s *Service) Unpin(ctx context.Context, userID, chatID string) error {
	if _, err := s.authorize(ctx, userID, chatID, perms.CanPinMessages); err != nil {
		return err
	}
	return s.db.ClearPin(ctx, chatID)
}

// IsPinned reports whether msgID is the conversation's current pin. Used by
// "delete for everyone" to decide whether to broadcast an unpin.
func (s *Service) IsPinned(ctx context.Context, chatID, msgID string) (bool, error) {
	pin, err := s.db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return pin.MessageID == msgID, nil
}

// Pinned returns the conversation's pinned message plus its stamp, or
// (nil, false, nil) when nothing is pinned. The observer hydrates per-observer
// reaction data on the returned message.
func (s *Service) Pinned(ctx context.Context, observer, chatID string) (*rpc.Message, bool, error) {
	pin, err := s.db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	row, err := s.db.MessageByID(ctx, chatID, pin.MessageID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	out := Proto(row)
	stampPinned(out, pin)
	if err := s.attachReactions(ctx, chatID, out, observer); err != nil {
		return nil, false, err
	}
	if err := s.attachPoll(ctx, chatID, out, observer); err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// stampIfPinned stamps a single message when it is the chat's current pin.
func (s *Service) stampIfPinned(ctx context.Context, chatID string, m *rpc.Message) error {
	if m.GetId() == "" {
		return nil
	}
	pin, err := s.db.PinnedMessage(ctx, chatID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if pin.MessageID == m.GetId() {
		stampPinned(m, pin)
	}
	return nil
}
