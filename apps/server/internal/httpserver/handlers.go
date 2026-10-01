package httpserver

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"bloom/server/internal/auth"
	"bloom/server/internal/chats"
	"bloom/server/internal/config"
	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
	"bloom/server/internal/users"
)

type Handlers struct {
	deps *Deps
}

// ---------------------------------------------------------------------------
// helpers

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "encoding error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// pbJSON renders a protobuf message in protojson camelCase so the client's
// protobuf-es types decode it without a mapper in sight.
func pbJSON(m proto.Message) json.RawMessage {
	b, err := protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(m)
	if err != nil {
		return json.RawMessage("{}")
	}
	return json.RawMessage(b)
}

func decodeJSON(r *http.Request, out any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(out)
}

// decodeProtoJSON decodes a protobuf message from its canonical JSON form.
//
// This is the counterpart to pbJSON, and it exists because a handler that
// speaks a protobuf type on the wire must use the same JSON dialect in both
// directions. Decoding with encoding/json instead would read protoc-gen-go's
// struct tags, which are the snake_case proto field names, while pbJSON emits
// the canonical lowerCamelCase names — so a client posting the JSON it just
// received would be rejected, or silently lose fields, purely because the two
// halves of one endpoint disagreed on a spelling.
//
// Unknown fields are rejected to match decodeJSON, so a typo surfaces as a 400
// rather than as a default-valued field.
func decodeProtoJSON(w http.ResponseWriter, r *http.Request, m proto.Message) error {
	defer r.Body.Close()
	// Same one-slack-over-the-configured-limit cap the upload path uses: these
	// bodies are a message envelope plus a caption, never a blob.
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	return protojson.UnmarshalOptions{DiscardUnknown: false}.Unmarshal(body, m)
}

func parseUintParam(r *http.Request, name string, def uint64) uint64 {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return def
	}
	return v
}

func parseLimit(r *http.Request, def int) int {
	n := int(parseUintParam(r, "limit", uint64(def)))
	if n <= 0 || n > 2000 {
		return def
	}
	return n
}

// ---------------------------------------------------------------------------
// auth

func (h *Handlers) requestCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Destination string `json:"destination"`
		Kind        string `json:"kind"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	err := h.deps.Auth.RequestCode(r.Context(), body.Destination, body.Kind, h.ip(r))
	switch {
	case errors.Is(err, auth.ErrInvalidDestination):
		writeError(w, http.StatusBadRequest, "invalid email or phone")
		return
	case auth.IsRateLimit(err):
		writeError(w, http.StatusTooManyRequests, "too many requests")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "failed to issue code")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) verifyCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Destination string `json:"destination"`
		Kind        string `json:"kind"`
		Code        string `json:"code"`
		Device      struct {
			Name      string `json:"name"`
			Platform  string `json:"platform"`
			UserAgent string `json:"user_agent"`
			ID        string `json:"id"`
		} `json:"device"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	dev := auth.DeviceInfo{Name: body.Device.Name, Platform: body.Device.Platform,
		UserAgent: body.Device.UserAgent, IP: h.ip(r), ID: body.Device.ID}
	res, err := h.deps.Auth.VerifyCode(r.Context(), body.Destination, body.Kind, body.Code, h.ip(r), dev)
	switch {
	case errors.Is(err, auth.ErrInvalidDestination):
		writeError(w, http.StatusBadRequest, "invalid email or phone")
		return
	case errors.Is(err, auth.ErrInvalidCode), errors.Is(err, auth.ErrCodeExpired):
		writeError(w, http.StatusBadRequest, "invalid or expired code")
		return
	case auth.IsRateLimit(err):
		writeError(w, http.StatusTooManyRequests, "too many attempts")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "verification failed")
		return
	}
	// The web build keeps its long-lived token in this cookie instead of JS
	// storage; the desktop build reads the same token from the response body.
	h.setRefreshCookie(w, r, res.RefreshToken, h.deps.Config.RefreshTokenTTL)
	writeJSON(w, http.StatusOK, authJSON(res))
}

func (h *Handlers) refresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
		Device       struct {
			Name      string `json:"name"`
			Platform  string `json:"platform"`
			UserAgent string `json:"user_agent"`
			ID        string `json:"id"`
		} `json:"device"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// The cookie is the web build's transport for the refresh token; the body is
	// the desktop build's (the keychain path, where the value must not live in a
	// cookie). An empty body means cookie mode.
	token := body.RefreshToken
	if token == "" {
		if c, err := r.Cookie(refreshCookieName); err == nil {
			token = c.Value
		}
	}
	res, err := h.deps.Auth.Refresh(r.Context(), token, h.ip(r),
		auth.DeviceInfo{Name: body.Device.Name, Platform: body.Device.Platform,
			UserAgent: body.Device.UserAgent, IP: h.ip(r), ID: body.Device.ID})
	switch {
	case errors.Is(err, auth.ErrInvalidToken), errors.Is(err, auth.ErrSessionRevoked):
		// The presented token is gone; drop the cookie so a stale web build does
		// not keep re-presenting it on every boot.
		h.clearRefreshCookie(w, r)
		writeError(w, http.StatusUnauthorized, "invalid session token")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "refresh failed")
		return
	}
	// The rotated token replaces the cookie, keeping web mode in step with the
	// rotation the body path goes through.
	h.setRefreshCookie(w, r, res.RefreshToken, h.deps.Config.RefreshTokenTTL)
	writeJSON(w, http.StatusOK, authJSON(res))
}

// refreshCookieName is the HttpOnly refresh-token cookie that the web build
// uses in place of JS-visible storage (localStorage is readable by any injected
// script). The desktop build never reads it: its requests carry no credentials,
// so the value is only ever returned in the response body for the keychain.
// Several tabs on the same device share that device's single session row, so
// the rotation races here are exactly the ones the shared localStorage scheme
// already had -- cookie mode is no worse.
const refreshCookieName = "bloom_refresh"

func (h *Handlers) setRefreshCookie(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isSecureRequest(h.deps.Config, r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(ttl.Seconds()),
	})
	w.Header().Add("Vary", "Cookie")
}

func (h *Handlers) clearRefreshCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isSecureRequest(h.deps.Config, r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	w.Header().Add("Vary", "Cookie")
}

// isSecureRequest reports whether the response travels over TLS, either
// directly or through a proxy that forwarded the scheme.
//
// The forwarded scheme is believed only from a configured trusted proxy, for the
// same reason ClientIP gates X-Forwarded-For on the same list: the header is
// attacker-controlled by anyone who can reach the origin directly. Where
// ClientIP that only weakens a rate-limit key, but here it decides the Secure
// cookie flag and whether HSTS is armed, so an untrusted hop must not be able to
// speak for the transport.
//
// Trusting nothing is the safe direction. A deployment that terminates TLS at a
// proxy it has not listed sees a false negative -- the cookie loses Secure and
// HSTS is skipped -- which degrades transport protection, whereas the false
// positive would assert https over a plaintext connection.
func isSecureRequest(cfg *config.Config, r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return false
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil || !cfg.TrustsProxy(addr) {
		return false
	}
	return true
}

func authJSON(res *auth.AuthResult) map[string]any {
	return map[string]any{
		"access_token":  res.AccessToken,
		"refresh_token": res.RefreshToken,
		"expires_in":    res.ExpiresIn,
		"user":          pbJSON(res.User),
	}
}

func (h *Handlers) listSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := h.deps.Auth.ListSessions(r.Context(), h.userID(r), h.sessionID(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list sessions")
		return
	}
	writeJSON(w, http.StatusOK, sessions)
}

func (h *Handlers) revokeSession(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	ok, err := h.deps.Auth.Revoke(r.Context(), h.userID(r), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to revoke session")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	// Close any live sockets bound to the revoked session, including the
	// requesting device if it revoked itself.
	h.deps.Gateway.RevokeSession(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// logout removes the caller's own current session (device). It is the
// server-side counterpart to the client's sign-out so the session does not
// linger in the device list. Live sockets bound to it are closed.
func (h *Handlers) logout(w http.ResponseWriter, r *http.Request) {
	sid := h.sessionID(r)
	if _, err := h.deps.Auth.Logout(r.Context(), h.userID(r), sid); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to log out")
		return
	}
	h.deps.Gateway.RevokeSession(r.Context(), sid)
	// The web build's refresh cookie must not outlive the session it names, or
	// the next boot would revive a session the user just revoked.
	h.clearRefreshCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------------------------------------------------------------------
// users

func (h *Handlers) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, meJSON(h.user(r)))
}

// meJSON renders the caller's profile and merges the users.privacy jsonb
// document (the wire User proto has no privacy field yet).
func meJSON(u *store.User) map[string]any {
	out := map[string]any{}
	if u != nil {
		_ = json.Unmarshal(pbJSON(users.ToProto(u, true)), &out)
		var privacy map[string]any
		if len(u.Privacy) > 0 {
			_ = json.Unmarshal(u.Privacy, &privacy)
		}
		if privacy != nil {
			out["privacy"] = privacy
		}
	}
	return out
}

func (h *Handlers) patchMe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DisplayName  *string `json:"display_name"`
		Username     *string `json:"username"`
		Bio          *string `json:"bio"`
		AvatarFileID *string `json:"avatar_file_id"`
		Privacy      *struct {
			LastSeen *string `json:"last_seen"`
		} `json:"privacy"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	in := users.UpdateIn{
		DisplayName: body.DisplayName,
		Username:    body.Username,
		Bio:         body.Bio,
	}
	if body.Privacy != nil {
		in.LastSeen = body.Privacy.LastSeen
	}
	if body.AvatarFileID != nil {
		// "" clears the avatar; otherwise the file must exist, be owned by
		// the caller, and be a photo before it can become a profile avatar.
		if *body.AvatarFileID != "" {
			if _, err := uuid.Parse(*body.AvatarFileID); err != nil {
				writeError(w, http.StatusBadRequest, "invalid avatar_file_id")
				return
			}
			row, err := h.deps.Files.OwnedFile(r.Context(), h.userID(r), *body.AvatarFileID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "avatar file not found or not owned")
				return
			}
			if row.Kind != store.FileKindPhoto {
				writeError(w, http.StatusBadRequest, "avatar must be a photo")
				return
			}
		}
		in.Avatar = body.AvatarFileID
	}
	_, err := h.deps.Users.UpdateProfile(r.Context(), h.userID(r), in)
	switch {
	case errors.Is(err, users.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid profile field")
		return
	case errors.Is(err, users.ErrTaken):
		writeError(w, http.StatusConflict, "username taken")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "profile update failed")
		return
	}
	u, err := h.deps.Users.Get(r.Context(), h.userID(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "profile update failed")
		return
	}
	writeJSON(w, http.StatusOK, meJSON(u))
}

func (h *Handlers) userSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	results, err := h.deps.Users.Search(r.Context(), q)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "search failed")
		return
	}
	items := make([]json.RawMessage, 0, len(results))
	for _, u := range results {
		items = append(items, pbJSON(u))
	}
	writeJSON(w, http.StatusOK, items)
}

func (h *Handlers) userGet(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	u, err := h.deps.Users.Get(r.Context(), id)
	switch {
	case errors.Is(err, users.ErrNotFound):
		writeError(w, http.StatusNotFound, "user not found")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	writeJSON(w, http.StatusOK, pbJSON(users.ToProto(u, u.ID == h.userID(r))))
}

// userContacts lists the caller's direct-chat peers (see migration 0004).
func (h *Handlers) userContacts(w http.ResponseWriter, r *http.Request) {
	users_, err := h.deps.Users.ListContacts(r.Context(), h.userID(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list contacts")
		return
	}
	items := make([]json.RawMessage, 0, len(users_))
	for _, u := range users_ {
		items = append(items, pbJSON(u))
	}
	writeJSON(w, http.StatusOK, items)
}

// ---------------------------------------------------------------------------
// chats

func (h *Handlers) chatDirect(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID string `json:"user_id"`
	}
	if err := decodeJSON(r, &body); err != nil || body.UserID == "" {
		writeError(w, http.StatusBadRequest, "user_id required")
		return
	}
	dto, err := h.deps.Chats.StartDirect(r.Context(), h.userID(r), body.UserID)
	switch {
	case errors.Is(err, chats.ErrNotFound):
		writeError(w, http.StatusNotFound, "user not found")
		return
	case errors.Is(err, chats.ErrInvalid):
		writeError(w, http.StatusBadRequest, "cannot start this chat")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "failed to start chat")
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

// chatSaved get-or-creates the caller's Saved Messages chat. It is idempotent
// so every device can call it on launch. Other connected devices of the same
// user are told to refetch their chat list, since the new chat changes it.
func (h *Handlers) chatSaved(w http.ResponseWriter, r *http.Request) {
	uid := h.userID(r)
	dto, err := h.deps.Chats.StartSaved(r.Context(), uid)
	if err != nil {
		slog.Warn("chat: start saved", "err", err, "uid", uid)
		writeError(w, http.StatusInternalServerError, "failed to open saved messages")
		return
	}
	h.broadcastChats(r, uid)
	writeJSON(w, http.StatusOK, dto)
}

func (h *Handlers) chatList(w http.ResponseWriter, r *http.Request) {
	list, err := h.deps.Chats.List(r.Context(), h.userID(r))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load chats")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (h *Handlers) chatPin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pinned bool `json:"pinned"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "pinned flag required")
		return
	}
	err := h.deps.Chats.Pin(r.Context(), h.userID(r), chi.URLParam(r, "id"), body.Pinned)
	if err != nil {
		h.chatErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatArchive(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Archived bool `json:"archived"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "archived flag required")
		return
	}
	err := h.deps.Chats.Archive(r.Context(), h.userID(r), chi.URLParam(r, "id"), body.Archived)
	if err != nil {
		h.chatErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatMute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Until *time.Time `json:"until"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	err := h.deps.Chats.Mute(r.Context(), h.userID(r), chi.URLParam(r, "id"), body.Until)
	if err != nil {
		h.chatErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatDelete(w http.ResponseWriter, r *http.Request) {
	if err := h.deps.Chats.Delete(r.Context(), h.userID(r), chi.URLParam(r, "id")); err != nil {
		h.chatErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// chatDraft persists the caller's per-chat draft ("PUT /chats/{id}/draft").
func (h *Handlers) chatDraft(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Draft string `json:"draft"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	err := h.deps.Chats.SaveDraft(r.Context(), h.userID(r), chi.URLParam(r, "id"), body.Draft)
	switch {
	case errors.Is(err, chats.ErrInvalid):
		writeError(w, http.StatusBadRequest, "draft too long")
		return
	case errors.Is(err, chats.ErrNotMember):
		writeError(w, http.StatusForbidden, "not a member")
		return
	case errors.Is(err, chats.ErrNotFound):
		writeError(w, http.StatusNotFound, "chat not found")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "failed to save draft")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) chatErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, chats.ErrNotMember):
		writeError(w, http.StatusForbidden, "not a member")
	case errors.Is(err, chats.ErrNotFound):
		writeError(w, http.StatusNotFound, "chat not found")
	default:
		slog.Warn("chat op failed", "err", err)
		writeError(w, http.StatusInternalServerError, "chat operation failed")
	}
}

func (h *Handlers) chatMessages(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	before := int64(parseUintParam(r, "before_seq", math.MaxUint64))
	if before < 0 {
		before = math.MaxInt64
	}
	msgs, watermark, err := h.deps.Messages.List(r.Context(), chatID, before, parseLimit(r, 50), h.userID(r))
	if err != nil {
		h.msgErr(w, err)
		return
	}
	// Best-effort: a failure here must not fail the page fetch, it only costs
	// the caller the initial receipt state (which the live stream restores).
	peerDelivered, peerRead, _ := h.deps.Messages.PeerWatermarks(r.Context(), chatID, h.userID(r))
	writeJSON(w, http.StatusOK, chatPageJSON(msgs, watermark, peerDelivered, peerRead))
}

func (h *Handlers) chatDifference(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	after := int64(parseUintParam(r, "after_seq", 0))
	msgs, watermark, err := h.deps.Messages.Difference(r.Context(), chatID, after, parseLimit(r, 1000), h.userID(r))
	if err != nil {
		h.msgErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, messagesJSON(msgs, watermark))
}

// chatSearch runs a full-text query against a single conversation. Wire shape
// is intentionally identical to chatMessages (messages + watermark) so the
// client reuses the same difference-style hydration path for reactions.
func (h *Handlers) chatSearch(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	q := r.URL.Query().Get("q")
	if strings.TrimSpace(q) == "" {
		writeError(w, http.StatusBadRequest, "q query parameter is required")
		return
	}
	before := int64(parseUintParam(r, "before_seq", math.MaxUint64))
	if before < 0 {
		before = math.MaxInt64
	}
	msgs, watermark, err := h.deps.Messages.Search(r.Context(), chatID, q, before, parseLimit(r, 50), h.userID(r))
	if err != nil {
		h.msgErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, messagesJSON(msgs, watermark))
}

func messagesJSON(msgs []*rpc.Message, watermark uint64) map[string]any {
	items := make([]json.RawMessage, 0, len(msgs))
	for _, m := range msgs {
		items = append(items, pbJSON(m))
	}
	return map[string]any{"messages": items, "watermark": watermark}
}

// chatPageJSON is messagesJSON plus the highest (delivered, read) watermarks
// reached by anyone other than the caller. The client seeds its per-message
// receipt ticks from these on open, so historical messages keep the read state
// they already had instead of reverting to "sent" until a new receipt arrives.
//
// Only the paginated-open endpoint sends these: the difference and search
// endpoints hydrate into an already-open conversation, where the live receipt
// stream is the source of truth.
func chatPageJSON(msgs []*rpc.Message, watermark, peerDelivered, peerRead uint64) map[string]any {
	body := messagesJSON(msgs, watermark)
	body["peer_delivered_seq"] = peerDelivered
	body["peer_read_seq"] = peerRead
	return body
}

// searchKinds maps the client's filter chips onto the stored messages.kind
// column. "" means "no filter". Unknown values make the handler 400.
//
// Every kind that kindFromRow can emit belongs here, because a kind missing from
// this map is one the index projects (see the file-name leaves in migration
// 0021) but the API refuses to filter on — the 400 is unreachable-looking from
// the client's side and invisible to the store-level tests, which call the
// service directly and never traverse this handler. TestSearchKindsCoversEveryStoredKind
// keeps the two sets in step.
var searchKinds = map[string]string{
	"": "", "text": "text", "media": "media", "file": "file",
	"voice": "voice", "video": "video", "sticker": "sticker",
	"gif":      "gif",
	"location": "location", "contact": "contact", "poll": "poll",
}

// searchKindList renders searchKinds' accepted values for error messages, so
// the 400 stays in step with the map instead of drifting from a hand-kept list.
func searchKindList() string {
	kinds := make([]string, 0, len(searchKinds))
	for k := range searchKinds {
		if k != "" {
			kinds = append(kinds, k)
		}
	}
	sort.Strings(kinds)
	return strings.Join(kinds, ", ")
}

// messageSearchGlobal runs a membership-gated full-text query across every
// conversation the caller belongs to, newest first. Optional kind narrows to
// text/media/file rows; before_ts + before_id paginate backwards past the
// previous page's last hit. Wire shape is {"messages": [...]} — each message
// carries its own conversation_id so the client can jump to the chat.
func (h *Handlers) messageSearchGlobal(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "q query parameter is required")
		return
	}
	kind := r.URL.Query().Get("kind")
	if _, ok := searchKinds[kind]; !ok {
		writeError(w, http.StatusBadRequest, "kind must be one of "+searchKindList())
		return
	}
	var beforeTS int64
	if v := r.URL.Query().Get("before_ts"); v != "" {
		ts, err := strconv.ParseInt(v, 10, 64)
		if err != nil || ts < 0 {
			writeError(w, http.StatusBadRequest, "before_ts must be a non-negative integer")
			return
		}
		beforeTS = ts
	}
	beforeID := r.URL.Query().Get("before_id")

	msgs, err := h.deps.Messages.GlobalSearch(r.Context(), q, kind, beforeTS, beforeID, parseLimit(r, 50), h.userID(r))
	if err != nil {
		h.msgErr(w, err)
		return
	}
	items := make([]json.RawMessage, 0, len(msgs))
	for _, m := range msgs {
		items = append(items, pbJSON(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": items})
}

// chatPinnedMessage returns the conversation's pinned message, or
// {"message": null} when nothing is pinned. Used to hydrate the banner when a
// conversation opens.
func (h *Handlers) chatPinnedMessage(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	msg, ok, err := h.deps.Messages.Pinned(r.Context(), h.userID(r), chatID)
	if err != nil {
		h.msgErr(w, err)
		return
	}
	var raw json.RawMessage
	if ok {
		raw = pbJSON(msg)
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": raw})
}

// chatMessagePin pins or unpins a message within a conversation (single pin per
// chat). The new state is broadcast to every member over the WS channel so the
// banner updates everywhere, including the requester's other devices.
func (h *Handlers) chatMessagePin(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	msgID := chi.URLParam(r, "messageId")
	if _, err := h.deps.Chats.Access(r.Context(), h.userID(r), chatID); err != nil {
		h.chatErr(w, err)
		return
	}
	var body struct {
		Pinned bool `json:"pinned"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "pinned flag required")
		return
	}
	var raw json.RawMessage
	if body.Pinned {
		msg, err := h.deps.Messages.Pin(r.Context(), h.userID(r), chatID, msgID)
		switch {
		case errors.Is(err, messages.ErrInvalid):
			writeError(w, http.StatusBadRequest, "invalid message")
			return
		case errors.Is(err, messages.ErrNotFound):
			writeError(w, http.StatusNotFound, "message not found")
			return
		case errors.Is(err, messages.ErrForbidden):
			writeError(w, http.StatusForbidden, "not permitted in this chat")
			return
		case err != nil:
			writeError(w, http.StatusInternalServerError, "pin failed")
			return
		}
		raw = pbJSON(msg)
		_ = h.deps.Gateway.PublishChat(r.Context(), chatID, &rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_MessagePinned{MessagePinned: &rpc.MessagePinned{
				ConversationId: chatID,
				MessageId:      msg.GetId(),
				PinnedBy:       h.userID(r),
				At:             msg.GetPinnedAt(),
				Message:        msg,
			}},
		})
	} else {
		if err := h.deps.Messages.Unpin(r.Context(), h.userID(r), chatID); err != nil {
			if errors.Is(err, messages.ErrForbidden) {
				writeError(w, http.StatusForbidden, "not permitted in this chat")
				return
			}
			writeError(w, http.StatusInternalServerError, "unpin failed")
			return
		}
		_ = h.deps.Gateway.PublishChat(r.Context(), chatID, &rpc.ServerEnvelope{
			Msg: &rpc.ServerEnvelope_MessagePinned{MessagePinned: &rpc.MessagePinned{
				ConversationId: chatID,
			}},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": raw})
}

func (h *Handlers) msgErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, messages.ErrNotFound):
		writeError(w, http.StatusNotFound, "no messages")
	case errors.Is(err, messages.ErrSendRateLimited):
		// Retry-After is the whole reason the throttle returns a duration: a
		// client can stop composing and re-enable its composer on a timer
		// instead of retrying into another refusal.
		var throttle *messages.ThrottleError
		wait := time.Minute
		if errors.As(err, &throttle) && throttle.RetryAfter > 0 {
			wait = throttle.RetryAfter
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "sending too fast")
	default:
		writeError(w, http.StatusInternalServerError, "message query failed")
	}
}
