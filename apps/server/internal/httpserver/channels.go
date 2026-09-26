package httpserver

// Channel HTTP surface: view beacons and discussion replies.
//
// View recording is REST rather than a WebSocket op on purpose. A beacon is
// fire-and-forget, arrives in bursts as a client scrolls, and has no reply the
// user is waiting for; putting it on the socket would spend a connection and a
// server-envelope on traffic that is pure bookkeeping. The response carries the
// new total so a client that renders a live counter needs no second fetch.
//
// Replying is also REST, unlike ordinary sending, because a reply names a post
// rather than a conversation: the channel it lands in is server-side from
// (channel, post), so a client cannot address a post it guessed wrong, and the
// client_message_id it sends is the idempotency key for that reply like any
// other send.
//
// The reply count is not denormalized anywhere, so a new reply has no stored
// total to bump and no reconciliation to do. The count comes back from the
// write itself, read back in the same transaction, so a client never has to
// guess whether its optimistic bump landed.

import (
	"errors"
	"log/slog"
	"math"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"morse/server/internal/messages"
	"morse/server/internal/rpc"
)

func (h *Handlers) messageView(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	msgID := chi.URLParam(r, "messageId")
	// Checked here as well as in the service: the handler check keeps an
	// unauthorized caller away from the store entirely, and the service check is
	// the one that has to be trusted by a non-HTTP caller.
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	counted, total, err := h.deps.Messages.RecordView(r.Context(), h.userID(r), chatID, msgID)
	if err != nil {
		h.messageErr(w, err)
		return
	}
	// counted=false is a successful no-op, not a failure: the viewer already
	// counted this view and the total they hold is still correct.
	writeJSON(w, http.StatusOK, map[string]any{"counted": counted, "view_count": total})
}

func (h *Handlers) messageComment(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	postID := chi.URLParam(r, "messageId")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	var req rpc.SendMessage
	if err := decodeProtoJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid reply")
		return
	}
	// The client addresses the post, not a conversation, so a conversation_id on
	// the wire is stale noise from a reused envelope. Overwriting it keeps the
	// service's consistency check meaningful instead of tripping over it.
	req.ConversationId = chatID
	if req.ClientMessageId == "" {
		req.ClientMessageId = uuid.NewString()
	}

	msg, replyCount, created, err := h.deps.Messages.Comment(r.Context(), h.userID(r), chatID, postID, &req)
	if err != nil {
		h.messageErr(w, err)
		return
	}
	if created {
		// A reply is a channel message, so it fans out on the channel and appears
		// in the normal message stream. That is why there is no separate thread
		// chat to publish to and no membership to add the commenter to.
		_ = h.deps.Gateway.PublishChat(r.Context(), chatID, &rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_MessageUpdated{MessageUpdated: &rpc.MessageUpdated{Message: msg}},
		})
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	// comment_count is the count as of this write, so a retry reports the same
	// total it did the first time and the client has nothing to reconcile.
	writeJSON(w, status, map[string]any{
		"message":       pbJSON(msg),
		"created":       created,
		"comment_count": replyCount,
	})
}

// messageReplies returns a post's replies for the inline expansion, oldest
// first. Paged on before_seq so a long discussion scrolls the same way the
// channel does.
func (h *Handlers) messageReplies(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	postID := chi.URLParam(r, "messageId")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	// before_seq defaults high, matching the message list: paging walks backwards
	// from the newest, and a client that has not loaded anything yet starts at the
	// end rather than the beginning.
	before := int64(parseUintParam(r, "before_seq", math.MaxInt64))
	limit := parseLimit(r, 50)
	limit = min(limit, 200)

	replies, err := h.deps.Messages.ListReplies(r.Context(), h.userID(r), chatID, postID, before, limit)
	if err != nil {
		h.messageErr(w, err)
		return
	}
	out := make([]any, 0, len(replies))
	for _, m := range replies {
		out = append(out, pbJSON(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"replies": out})
}

// chatDiscussions turns a channel's discussion surface on or off.
//
// This is a chat-level setting rather than a per-post one, so it hangs off the
// chat route with a PATCH on a named subresource. The response carries the
// resulting flag because the write is what the client renders, and echoing it
// means a client that raced two toggles shows the one the server kept.
func (h *Handlers) chatDiscussions(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Enabled == nil {
		// A missing "enabled" is a bad request rather than a default: silently
		// turning discussions off because a client forgot a field is not a
		// failure anyone would enjoy debugging.
		writeError(w, http.StatusBadRequest, "enabled is required")
		return
	}
	if err := h.deps.Messages.SetDiscussions(r.Context(), h.userID(r), chatID, *body.Enabled); err != nil {
		h.messageErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"discussions_enabled": *body.Enabled})
}

// messageErr maps the messages package's errors for the channel surface.
//
// ErrForbidden and ErrNotFound stay distinct because these handlers have
// already confirmed access at the top of the request, so a forbidden result is a
// real permission answer for a user already known to be in the chat. Where the
// two must be indistinguishable — a non-member probing for a post — the access
// check above has already produced the same answer for both.
//
// ErrDiscussionsDisabled gets its own status with a stable machine-readable
// code. A 403 with a prose body would be indistinguishable from a permission
// problem, and a client that cannot tell them apart will show the wrong message
// to a user who is perfectly allowed to reply — the admin just turned the
// surface off since they last looked.
func (h *Handlers) messageErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, messages.ErrInvalid):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, messages.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, messages.ErrForbidden):
		writeError(w, http.StatusForbidden, "not permitted in this chat")
	case errors.Is(err, messages.ErrDiscussionsDisabled):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		// Written by hand rather than through writeError because the code has to
		// be a stable token a client switches on, not a string it pattern-matches.
		_, _ = w.Write([]byte(`{"error":"discussions_disabled"}`))
	default:
		slog.Warn("channel: request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "request failed")
	}
}
