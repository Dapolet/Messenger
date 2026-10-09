package httpserver

// Bot routes.
//
// Two authentication schemes appear here and the difference is the whole point of
// the design:
//
//   - Owner routes (register, rotate, delete, webhook) authenticate as a user
//     with a session and are scoped by owner_user_id in the query, so one person
//     cannot rotate another's bot even by knowing its id.
//   - Bot routes (send, updates) authenticate with a bot token, a bearer
//     credential with no session and no user behind it.
//   - The webhook ingress is public and gated by the secret in its path.
//
// The webhook route sits in the router's public group rather than the
// authenticated one, for the same reason invite links do: the caller is a bot's
// own server, which is by definition not a member of anything and has no session
// to present. The path secret is the credential, and only its sha256 is stored.

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"

	"bloom/server/internal/bots"
	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

// botFromBearer reads a bot token from the Authorization header.
func botFromBearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || h[:len(prefix)] != prefix {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

func (h *Handlers) botAuth(w http.ResponseWriter, r *http.Request) (*store.Bot, bool) {
	// A server with no bots service cannot authenticate any bot, and "cannot
	// authenticate" is an authentication answer rather than a crash. Failing
	// closed matters more than the status code here: the alternative — a nil
	// dereference into Recoverer — turns a wiring mistake into a 500 that reads
	// like a server fault instead of a refusal. The error is logged loudly so a
	// deployment that forgot to wire bots is still diagnosable.
	if h.deps.Bots == nil {
		slog.Error("bot route reached with no bots service wired")
		writeError(w, http.StatusUnauthorized, "invalid bot token")
		return nil, false
	}
	bot, err := h.deps.Bots.Authenticate(r.Context(), botFromBearer(r))
	if err != nil {
		// 401 for every failure, including "no such bot". Distinguishing them
		// would make this an oracle for enumerating bot ids.
		writeError(w, http.StatusUnauthorized, "invalid bot token")
		return nil, false
	}
	return bot, true
}

// botSelf is the path segment a bot uses in place of its own id. The bearer token
// already resolves to exactly one bot, so a caller that only holds its own token
// should not have to also know its user id. User ids are UUIDs, so this can never
// collide with a real bot id.
const botSelf = "me"

// requireThisBot enforces that the token presented is the bot named in the path.
// Without it a valid token for bot A could post as bot B simply by naming B in
// the path, which makes every "acts as its own identity" claim in the bot
// security model false. The self-reference in botSelf is exempt: it names the
// token's own bot, so there is nothing to mismatch.
func requireThisBot(w http.ResponseWriter, r *http.Request, bot *store.Bot) bool {
	if id := chi.URLParam(r, "id"); id != botSelf && id != bot.UserID {
		writeError(w, http.StatusForbidden, "token does not match this bot")
		return false
	}
	return true
}

type botCreateReq struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
}

type botDTO struct {
	UserID      string  `json:"user_id"`
	OwnerID     string  `json:"owner_id"`
	Username    string  `json:"username"`
	DisplayName string  `json:"display_name"`
	WebhookURL  *string `json:"webhook_url,omitempty"`
	CreatedAt   string  `json:"created_at"`
}

func botPublicDTO(p store.Public) botDTO {
	return botDTO{
		UserID: p.UserID, OwnerID: p.OwnerID,
		Username: p.Username, DisplayName: p.DisplayName,
		WebhookURL: p.WebhookURL, CreatedAt: p.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// botsService returns the bots service, or refuses the request. The owner-side
// bot routes are authenticated as a user, so an unwired service there cannot be
// answered as "invalid bot token": the caller's credential was fine and the
// server is the thing that is missing a dependency. 503 says that, where 401
// would send a correct client off to re-login into the same refusal.
//
// The nil check is not defensive decoration. A nil *bots.Service is a usable
// value to call a method on, so without this the first register request of a
// server that forgot to wire bots panics on s.db inside the service, and the
// Recoverer turns a wiring mistake into a 500 that reads as a server fault.
func (h *Handlers) botsService(w http.ResponseWriter) (*bots.Service, bool) {
	if h.deps.Bots == nil {
		slog.Error("bot route reached with no bots service wired")
		writeError(w, http.StatusServiceUnavailable, "bots are not available on this server")
		return nil, false
	}
	return h.deps.Bots, true
}

func (h *Handlers) botRegister(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	var req botCreateReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed body")
		return
	}
	pub, token, err := svc.Register(r.Context(), h.userID(r), bots.RegisterInput{
		Username: req.Username, DisplayName: req.DisplayName,
	})
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	// The token appears in this response and nowhere else, ever: not logged, not
	// audited, not recoverable. A caller that loses it must rotate, which is why
	// there is no endpoint that can show it again.
	writeJSON(w, http.StatusCreated, map[string]any{
		"bot":   botPublicDTO(*pub),
		"token": token,
	})
}

func (h *Handlers) botList(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	list, err := svc.List(r.Context(), h.userID(r))
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	out := make([]botDTO, 0, len(list))
	for _, p := range list {
		out = append(out, botPublicDTO(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"bots": out})
}

func (h *Handlers) botGet(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	pub, err := svc.Get(r.Context(), h.userID(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, botPublicDTO(*pub))
}

// botMe answers "which bot is this token", and nothing about anyone else. Unlike
// botGet it needs no owner relationship: the token already proved which bot is
// asking, and botAuth has the row in hand, so the answer is a projection of that
// row rather than a lookup that would have to re-prove ownership the caller
// cannot satisfy. A bot asking about itself is not a privilege question.
func (h *Handlers) botMe(w http.ResponseWriter, r *http.Request) {
	bot, ok := h.botAuth(w, r)
	if !ok {
		return
	}
	if !requireThisBot(w, r, bot) {
		return
	}
	writeJSON(w, http.StatusOK, botPublicDTO(bot.Public()))
}

func (h *Handlers) botDelete(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	if err := svc.Delete(r.Context(), h.userID(r), chi.URLParam(r, "id")); err != nil {
		h.writeBotError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) botRotateToken(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	token, err := svc.RotateToken(r.Context(), h.userID(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token})
}

type botWebhookReq struct {
	URL string `json:"url"`
}

func (h *Handlers) botSetWebhook(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	var req botWebhookReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed body")
		return
	}
	secret, err := svc.SetWebhook(r.Context(), h.userID(r), chi.URLParam(r, "id"), req.URL)
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	if req.URL == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cleared": true})
		return
	}
	// The path secret is returned exactly once, for the same reason the token is.
	writeJSON(w, http.StatusOK, map[string]any{
		"url":          req.URL,
		"secret":       secret,
		"webhook_path": bots.WebhookSecretPathFor(chi.URLParam(r, "id"), secret),
	})
}

type botAddReq struct {
	BotUserID string `json:"bot_user_id"`
}

func (h *Handlers) botAddToChat(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	var req botAddReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed body")
		return
	}
	if err := svc.AddToChat(r.Context(), h.userID(r), chi.URLParam(r, "id"), req.BotUserID); err != nil {
		h.writeBotError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) botRemoveFromChat(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	err := svc.RemoveFromChat(r.Context(), h.userID(r),
		chi.URLParam(r, "id"), chi.URLParam(r, "botId"))
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// botSendReq is a bot's own send. The envelope is decoded with
// DisallowUnknownFields to match decodeJSON, and the content half is protojson so
// the bot speaks the same dialect the client does for every other message.
type botSendReq struct {
	ConversationID  string          `json:"conversation_id"`
	ClientMessageID string          `json:"client_message_id"`
	ReplyToSeq      *uint64         `json:"reply_to_seq"`
	Content         json.RawMessage `json:"content"`
}

func (h *Handlers) botSendMessage(w http.ResponseWriter, r *http.Request) {
	bot, ok := h.botAuth(w, r)
	if !ok {
		return
	}
	if !requireThisBot(w, r, bot) {
		return
	}
	var req botSendReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed body")
		return
	}
	if len(req.Content) == 0 {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	var content rpc.MessageContent
	// DiscardUnknown is false, so a bot that misspells a content field gets a 400
	// naming the problem rather than a message with a silently default-valued
	// field. The same rule the client-facing routes follow.
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(req.Content, &content); err != nil {
		writeError(w, http.StatusBadRequest, "content is not a valid MessageContent")
		return
	}
	msg, err := h.deps.Bots.Send(r.Context(), bot.UserID, bots.SendRequest{
		ConversationID:  req.ConversationID,
		ClientMessageID: req.ClientMessageID,
		Content:         &content,
		ReplyToSeq:      req.ReplyToSeq,
	})
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	// Store alone is not delivery. A bot sends over HTTP rather than a socket, so
	// nothing else fans this message out: without this publish the reply is in the
	// database and invisible to everyone in the chat until they refetch. Same
	// envelope a socket send produces, so a client cannot tell how it arrived.
	// Push is the gateway's job (notifyPush) and is not duplicated here.
	if h.deps.Gateway != nil {
		_ = h.deps.Gateway.PublishChat(r.Context(), req.ConversationID, &rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_NewMessages{NewMessages: &rpc.NewMessages{
				Messages: []*rpc.Message{msg},
			}},
		})
	}
	writeJSON(w, http.StatusOK, pbJSON(msg))
}

type botEditReq struct {
	ConversationID string          `json:"conversation_id"`
	Content        json.RawMessage `json:"content"`
}

// botEditMessage rewrites one of the bot's own messages.
//
// The whole reason this route exists is the inline keyboard: a button tap can
// come back as an answer, and answering by editing the message the button is
// attached to keeps the conversation in one place instead of appending a new
// message under the last one.
//
// Scoped to the bot's own message inside bots.Service, so it is not this
// handler's job to enforce and cannot be forgotten by a caller that skips it.
func (h *Handlers) botEditMessage(w http.ResponseWriter, r *http.Request) {
	bot, ok := h.botAuth(w, r)
	if !ok {
		return
	}
	if !requireThisBot(w, r, bot) {
		return
	}
	var req botEditReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed body")
		return
	}
	if len(req.Content) == 0 {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}
	var content rpc.MessageContent
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(req.Content, &content); err != nil {
		writeError(w, http.StatusBadRequest, "content is not a valid MessageContent")
		return
	}
	msg, err := h.deps.Bots.Edit(r.Context(), bot.UserID,
		req.ConversationID, chi.URLParam(r, "messageId"), &content)
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	// MessageUpdated, not NewMessages: the message already exists and already has
	// a seq, so a client that appended it would duplicate the row in its list.
	// This is the same envelope the socket edit path publishes, so a client
	// cannot tell an edited-over-HTTP message from an edited-over-socket one.
	if h.deps.Gateway != nil {
		_ = h.deps.Gateway.PublishChat(r.Context(), req.ConversationID, &rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_MessageUpdated{
				MessageUpdated: &rpc.MessageUpdated{Message: msg},
			},
		})
	}
	writeJSON(w, http.StatusOK, pbJSON(msg))
}

// botGetUpdates is the long-poll. The timeout is clamped server-side rather than
// trusted from the query string: a caller asking to hold a connection for an hour
// would otherwise pin a goroutine and a socket for an hour.
func (h *Handlers) botGetUpdates(w http.ResponseWriter, r *http.Request) {
	bot, ok := h.botAuth(w, r)
	if !ok {
		return
	}
	if !requireThisBot(w, r, bot) {
		return
	}
	timeout := 25 * time.Second
	if v := r.URL.Query().Get("timeout"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			timeout = time.Duration(secs) * time.Second
		}
	}
	// Clamped below the server's 60s WriteTimeout, and deliberately so. A poll
	// that holds for exactly as long as the write timeout is cut off mid-response
	// with no body, which a bot cannot distinguish from a crashed connection; the
	// honest answer is to let the poll expire and return an empty list while there
	// is still time to write it.
	if timeout > 45*time.Second {
		timeout = 45 * time.Second
	}
	updates, err := h.deps.Bots.GetUpdates(r.Context(), bot.UserID, timeout)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "update queue unavailable")
		return
	}
	// An expired poll is a success with an empty list, not a 204, so a client has
	// one response shape to handle.
	writeJSON(w, http.StatusOK, map[string]any{"updates": updates})
}

type botCallbackReq struct {
	CallbackData string `json:"callback_data"`
}

// messageCallback routes a button tap. The bot is not named by the caller — it is
// resolved from the message that carries the button, so the endpoint cannot be
// used to steer a tap at a bot that did not post it.
func (h *Handlers) messageCallback(w http.ResponseWriter, r *http.Request) {
	svc, ok := h.botsService(w)
	if !ok {
		return
	}
	var req botCallbackReq
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed body")
		return
	}
	res, err := svc.HandleCallback(r.Context(), h.userID(r),
		chi.URLParam(r, "id"), chi.URLParam(r, "messageId"), req.CallbackData)
	if err != nil {
		h.writeBotError(w, err)
		return
	}
	// accepted, not delivered. The fan-out is queued onto the dispatch pool, so by
	// the time this is written the bot may not have been told yet. Saying
	// "delivered" would be a promise the endpoint cannot keep, and a client that
	// trusted it would treat a webhook that later failed as a bot bug.
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted":  true,
		"update_id": res.Update.UpdateID,
	})
}

// botWebhookIngress is the public entry point for webhook delivery.
//
// Public in the routing sense, gated in the credential sense: the 256-bit secret
// in the path is the authorization, exactly as an invite link's token is.
func (h *Handlers) botWebhookIngress(w http.ResponseWriter, r *http.Request) {
	botUserID := chi.URLParam(r, "id")
	secretToken := chi.URLParam(r, "secret")
	if _, err := uuid.Parse(botUserID); err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if h.deps.Bots == nil {
		slog.Error("webhook ingress reached with no bots service wired")
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	bot, err := h.deps.Bots.AuthenticateSecret(r.Context(), botUserID, secretToken)
	if err != nil {
		// 404 rather than 403: a wrong secret must not confirm the bot exists,
		// since the secret is the only thing that grants access to it.
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	// The body is whatever the bot's own server chose to send — Bloom is the
	// caller here, not the recipient, and the acknowledgement is all that comes
	// back. Size-capped and drained so the connection can be reused; never
	// parsed, because a bot's inbound payload is its own protocol.
	_, _ = io.Copy(io.Discard, io.LimitReader(http.MaxBytesReader(w, r.Body, 1<<20), 1<<20))
	h.deps.Bots.RecordWebhookIngress(r.Context(), bot.UserID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// writeBotError maps a bots or messages error to a status.
//
// The messages errors are honoured rather than flattened: a bot posting into a
// chat it was removed from deserves the same answer a user would get, and
// "internal error" for "you are not a member" would send bot authors looking in
// the wrong place entirely.
func (h *Handlers) writeBotError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, bots.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, bots.ErrNotAuthorized):
		writeError(w, http.StatusUnauthorized, "invalid bot token")
	case errors.Is(err, bots.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, bots.ErrNotMember):
		writeError(w, http.StatusForbidden, "not a member of that conversation")
	case errors.Is(err, bots.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, bots.ErrNoSender):
		// A wiring fault, not a client mistake: the server has no message sender
		// so it cannot honour a send. 500, and it should be visible as one.
		writeError(w, http.StatusInternalServerError, "bot sending is not configured")
	case errors.Is(err, store.ErrBotNotFound), errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrNotBot):
		writeError(w, http.StatusBadRequest, "user is not a bot")
	case errors.Is(err, messages.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, messages.ErrForbidden), errors.Is(err, messages.ErrNotOwned):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, messages.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
