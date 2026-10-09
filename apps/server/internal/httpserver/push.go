package httpserver

import (
	"errors"
	"net/http"

	"bloom/server/internal/push"
)

func (h *Handlers) pushKey(w http.ResponseWriter, r *http.Request) {
	if h.deps.Push == nil {
		writeJSON(w, http.StatusOK, map[string]any{"publicKey": "", "enabled": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"publicKey": h.deps.Push.PublicKey(),
		"enabled":   h.deps.Push.Enabled(),
	})
}

func (h *Handlers) pushSubscribe(w http.ResponseWriter, r *http.Request) {
	if h.deps.Push == nil || !h.deps.Push.Enabled() {
		writeError(w, http.StatusServiceUnavailable, "push is not configured")
		return
	}
	var body struct {
		Keys struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Endpoint == "" || body.Keys.P256dh == "" || body.Keys.Auth == "" {
		writeError(w, http.StatusBadRequest, "endpoint and keys are required")
		return
	}
	if err := h.deps.Push.Subscribe(r.Context(), h.userID(r), body.Endpoint, body.Keys.P256dh, body.Keys.Auth); err != nil {
		if errors.Is(err, push.ErrEndpoint) {
			writeError(w, http.StatusBadRequest, "unsupported or unsafe push endpoint")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to store subscription")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handlers) pushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Endpoint == "" {
		writeError(w, http.StatusBadRequest, "endpoint is required")
		return
	}
	if h.deps.Push == nil {
		writeError(w, http.StatusServiceUnavailable, "push is not configured")
		return
	}
	if err := h.deps.Push.Unsubscribe(r.Context(), h.userID(r), body.Endpoint); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to remove subscription")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
