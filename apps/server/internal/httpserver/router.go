package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"bloom/server/internal/auth"
	"bloom/server/internal/chats"
	"bloom/server/internal/config"
	"bloom/server/internal/files"
	"bloom/server/internal/folders"
	"bloom/server/internal/messages"
	"bloom/server/internal/observability"
	"bloom/server/internal/push"
	"bloom/server/internal/store"
	"bloom/server/internal/users"
	"bloom/server/internal/wsgateway"
)

// Deps wires every component the HTTP surface needs.
type Deps struct {
	Config   *config.Config
	DB       *store.DB
	Metrics  *observability.Metrics
	Checker  *observability.Checker
	Auth     *auth.AuthService
	Users    *users.Service
	Chats    *chats.Service
	Messages *messages.Service
	Files    *files.Service
	Folders  *folders.Service
	Gateway  *wsgateway.Gateway
	Push     *push.Service
}

// NewRouter assembles the chi router with security/observability middleware.
func NewRouter(d *Deps) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(realIP(d.Config))
	r.Use(securityHeaders)
	r.Use(cors(d.Config))
	r.Use(accessLog(d.Metrics))

	r.Get("/healthz", d.Checker.Handle)
	r.Get("/readyz", d.Checker.Handle)
	r.Get("/metrics", d.Metrics.Handler().ServeHTTP)

	h := &Handlers{deps: d}

	r.Route("/v1", func(v chi.Router) {
		v.Post("/auth/request-code", h.requestCode)
		v.Post("/auth/verify-code", h.verifyCode)
		v.Post("/auth/refresh", h.refresh)

		v.Group(func(a chi.Router) {
			a.Use(h.requireAuth)
			a.Get("/me", h.me)
			a.Patch("/me", h.patchMe)
			a.Get("/permissions", h.permissionCatalogue)
			a.Get("/users/search", h.userSearch)
			a.Get("/users/contacts", h.userContacts)
			a.Get("/users/{id}", h.userGet)
			a.Get("/auth/sessions", h.listSessions)
			a.Get("/push/key", h.pushKey)
			a.Post("/auth/sessions/{id}/revoke", h.revokeSession)
			a.Post("/auth/logout", h.logout)

			a.Post("/chats/direct", h.chatDirect)
			a.Post("/chats/saved", h.chatSaved)
			a.Post("/chats/group", h.chatGroupCreate)
			a.Get("/chats", h.chatList)
			a.Post("/chats/{id}/pin", h.chatPin)
			a.Post("/chats/{id}/archive", h.chatArchive)
			a.Post("/chats/{id}/mute", h.chatMute)
			a.Delete("/chats/{id}", h.chatDelete)
			a.Patch("/chats/{id}", h.chatGroupUpdate)
			a.Put("/chats/{id}/draft", h.chatDraft)
			a.Get("/chats/{id}/info", h.chatGroupInfo)
			a.Post("/chats/{id}/members", h.chatGroupMembersAdd)
			a.Delete("/chats/{id}/members/{userId}", h.chatGroupMemberRemove)
			a.Post("/chats/{id}/members/{userId}/role", h.chatGroupMemberRole)
			a.Put("/chats/{id}/members/{userId}/permissions", h.chatGroupMemberPerms)
			a.Post("/chats/{id}/members/{userId}/transfer", h.chatGroupTransfer)
			a.Post("/chats/{id}/leave", h.chatGroupLeave)
			a.Post("/chats/{id}/invites", h.chatInviteCreate)
			a.Get("/chats/{id}/invites", h.chatInviteList)
			a.Delete("/chats/{id}/invites/{linkId}", h.chatInviteRevoke)
			a.Post("/chats/{id}/join-requests", h.joinRequestsList)
			a.Post("/chats/{id}/join-requests/{reqId}/decide", h.joinRequestDecide)
			a.Post("/chats/invites/redeem", h.chatInviteRedeem)
			a.Get("/chats/{id}/messages", h.chatMessages)
			a.Get("/chats/{id}/difference", h.chatDifference)
			a.Get("/chats/{id}/search", h.chatSearch)
			a.Get("/chats/{id}/pinned", h.chatPinnedMessage)
			a.Post("/chats/{id}/messages/{messageId}/pin", h.chatMessagePin)
			a.Post("/chats/{id}/messages/{messageId}/view", h.messageView)
			a.Post("/chats/{id}/messages/{messageId}/replies", h.messageComment)
			a.Get("/chats/{id}/messages/{messageId}/replies", h.messageReplies)
			a.Patch("/chats/{id}/discussions", h.chatDiscussions)

			a.Get("/search/messages", h.messageSearchGlobal)

			a.Get("/folders", h.foldersList)
			a.Post("/folders", h.foldersCreate)
			a.Put("/folders/order", h.foldersReorder)
			a.Patch("/folders/{id}", h.foldersUpdate)
			a.Delete("/folders/{id}", h.foldersDelete)

			a.Post("/files", h.fileUpload)
			a.Get("/files/{id}", h.fileGet)
			a.Patch("/files/{id}/thumbnail", h.fileLinkThumbnail)
			a.Post("/files/upload", h.chunkedUploadInit)
			a.Put("/files/upload/{uploadId}/parts/{partNumber}", h.chunkedUploadPart)
			a.Post("/files/upload/{uploadId}/complete", h.chunkedUploadComplete)
			a.Delete("/files/upload/{uploadId}", h.chunkedUploadAbort)

			a.Post("/push/subscribe", h.pushSubscribe)
			a.Post("/push/unsubscribe", h.pushUnsubscribe)
		})

		v.Get("/ws", d.Gateway.HandleWS)
	})
	return r
}

// ---- middleware ----

// realIP resolves the client address, preferring X-Forwarded-For only when the
// immediate peer is a configured trusted proxy.
//
// The header is attacker-controlled: anything on the path can put a value in it.
// Honouring it unconditionally means a caller picks their own rate-limit
// identity per request and the OTP request/verify ceilings never bind -- so the
// header is believed only when the socket it arrived on belongs to
// Config.TrustedProxies. With no proxies configured (the default) the header is
// ignored entirely and the peer address is used, which is the fail-closed
// direction: a shared bucket is inconvenient, an unbounded one is not.
//
// The leftmost entry is the original client, since each proxy appends. The
// resolve logic lives on Config.ClientIP so the websocket handshake keys on the
// very same identity.
func realIP(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), ctxIP{}, cfg.ClientIP(
				r.RemoteAddr, r.Header.Get("X-Forwarded-For")))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:")
		next.ServeHTTP(w, r)
	})
}

// cors serves the allowlist of exact browser origins from BLOOM_CORS_ORIGINS.
//
// The refresh flow carries a credentials-mode cookie (the web build's storage
// for the long-lived token), so Access-Control-Allow-Credentials can never be
// paired with a reflected origin. Outside production the list may be empty and
// the request origin is reflected for the one-box `go run` dev stack; in
// production the config guard (config.validateProduction) refuses a boot
// without the allowlist, so an unlisted origin simply gets no CORS headers and
// the browser blocks the response.
func cors(cfg *config.Config) func(http.Handler) http.Handler {
	allowed := make(map[string]bool, len(cfg.CORSOrigins))
	for _, o := range cfg.CORSOrigins {
		allowed[o] = true
	}
	reflectUnknown := cfg.AppEnv != "production"
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin != "" && (allowed[origin] || reflectUnknown) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				w.Header().Set("Access-Control-Max-Age", "3600")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func accessLog(metrics *observability.Metrics) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(rw, r)
			metrics.HTTPRequests.WithLabelValues(r.Method, "v1", statusClass(rw.Status())).Inc()
		})
	}
}

func statusClass(status int) string {
	switch {
	case status < 300:
		return "2xx"
	case status < 400:
		return "3xx"
	case status < 500:
		return "4xx"
	default:
		return "5xx"
	}
}

// bearerToken extracts the Authorization: Bearer value.
func bearerToken(r *http.Request) string {
	parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return strings.TrimSpace(parts[1])
	}
	return ""
}

// requireAuth validates the bearer token, session liveness, and loads the user.
func (h *Handlers) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		claims, err := h.deps.Auth.ParseAccessToken(token)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid token")
			return
		}
		uid, err := h.deps.Auth.ResolveSession(r.Context(), claims.SessionID)
		if err != nil {
			if errors.Is(err, auth.ErrSessionRevoked) {
				writeError(w, http.StatusUnauthorized, "session revoked")
				return
			}
			writeError(w, http.StatusUnauthorized, "inactive session")
			return
		}
		u, err := h.deps.Users.Get(r.Context(), uid)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unknown user")
			return
		}
		ctx := context.WithValue(r.Context(), ctxUser{}, u)
		ctx = context.WithValue(ctx, ctxSessionID{}, claims.SessionID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// handlerContext helpers --------------------------------------------------------------------

type ctxUser struct{}
type ctxSessionID struct{}
type ctxIP struct{}

func (h *Handlers) ip(r *http.Request) string {
	if v, ok := r.Context().Value(ctxIP{}).(string); ok {
		return v
	}
	return ""
}

func (h *Handlers) sessionID(r *http.Request) string {
	if v, ok := r.Context().Value(ctxSessionID{}).(string); ok {
		return v
	}
	return ""
}

func (h *Handlers) userID(r *http.Request) string {
	u := h.user(r)
	if u == nil {
		return ""
	}
	return u.ID
}

func (h *Handlers) user(r *http.Request) *store.User {
	if v, ok := r.Context().Value(ctxUser{}).(*store.User); ok {
		return v
	}
	return nil
}

// writeError is the JSON error envelope used by all handlers.
func writeError(w http.ResponseWriter, status int, message string) {
	slog.Debug("http error", "status", status, "message", message)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + jsonEscape(message) + `"}`))
}

func jsonEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var _ = chats.DTO{}
