package httpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"bloom/server/internal/store"
)

// TestBotRoutesRefuseAnUnwiredService: a nil *bots.Service is a callable value,
// so every owner-side bot route has to check. Without the check the first
// register request of an unwired server panics on s.db inside the service and
// comes back as a 500 that reads like a server fault rather than the missing
// dependency it is.
//
// The handlers are called directly rather than through the router, because
// requireAuth would answer 401 for the fake session below and the check would
// never run.
func TestBotRoutesRefuseAnUnwiredService(t *testing.T) {
	h := &Handlers{deps: &Deps{}}
	handlers := map[string]http.HandlerFunc{
		"POST /v1/bots":                             h.botRegister,
		"GET /v1/bots":                              h.botList,
		"POST /v1/bots/{id}/token":                  h.botRotateToken,
		"PUT /v1/bots/{id}/webhook":                 h.botSetWebhook,
		"POST /v1/chats/{id}/bots":                  h.botAddToChat,
		"DELETE /v1/chats/{id}/bots/{botId}":        h.botRemoveFromChat,
		"POST /v1/chats/{id}/messages/{m}/callback": h.messageCallback,
	}

	for name, fn := range handlers {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(strings.Fields(name)[0], "/", strings.NewReader("{}"))
			req = withURLParams(req, map[string]string{"id": "bot-uuid-1", "botId": "bot-uuid-2", "messageId": "msg-1"})
			rec := httptest.NewRecorder()

			fn(rec, req) // a panic here fails the test rather than 500ing it

			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d, want 503", rec.Code)
			}
		})
	}
}

// withURLParams puts chi route params on a request that never went through a
// router, which is how the handlers under test read {id} and friends.
func withURLParams(req *http.Request, params map[string]string) *http.Request {
	rctx := chi.NewRouteContext()
	for k, v := range params {
		rctx.URLParams.Add(k, v)
	}
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

// requireThisBot is the whole of "a bot may only act as itself". The /me alias
// exists so a caller holding only its token does not also have to know its user
// id, and it must not become a way around the check: "me" resolves to the token's
// own bot, never to another one.
func TestRequireThisBotAcceptsSelfAndRejectsOtherBots(t *testing.T) {
	cases := []struct {
		name   string
		pathID string
		want   int
	}{
		{"the bot's own id", "bot-uuid-1", http.StatusOK},
		{"the self alias", botSelf, http.StatusOK},
		{"another bot's id", "bot-uuid-2", http.StatusForbidden},
		{"an id that merely contains the bot's", "x-bot-uuid-1", http.StatusForbidden},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := chi.NewRouter()
			r.Get("/bots/{id}", func(w http.ResponseWriter, req *http.Request) {
				if !requireThisBot(w, req, &store.Bot{UserID: "bot-uuid-1"}) {
					return
				}
				w.WriteHeader(http.StatusOK)
			})

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/bots/"+tc.pathID, nil))
			if rec.Code != tc.want {
				t.Fatalf("path id %q with this bot's token: got %d, want %d", tc.pathID, rec.Code, tc.want)
			}
		})
	}
}

// The me alias is only a shorter spelling of the same check, so it has to keep
// arriving as the id param. A literal /bots/me route would leave chi with no id
// to compare and would let any future route that names its param differently
// skip the check entirely; this pins the constraint that prevents that.
func TestMeRoutesStillCarryTheIDParamIntoTheCheck(t *testing.T) {
	r := chi.NewRouter()
	r.Get("/bots/{id:me}/messages", func(w http.ResponseWriter, req *http.Request) {
		if !requireThisBot(w, req, &store.Bot{UserID: "bot-uuid-1"}) {
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	cases := []struct {
		path string
		want int
	}{
		{"/bots/me/messages", http.StatusOK},
		{"/bots/bot-uuid-1/messages", http.StatusNotFound},
		{"/bots/bot-uuid-2/messages", http.StatusNotFound},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.want {
			t.Fatalf("%s: got %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
}
