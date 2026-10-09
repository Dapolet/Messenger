package httpserver

// GET /v1/gifs — the GIF picker's search.
//
// This is the server's whole involvement in the GIF feature: it holds the
// provider credential, it is the only party that talks to the provider, and it
// returns urls. It does not proxy the bytes. A proxy would be a large amount of
// new code for a cache nobody has measured yet, and it would put every GIF
// through this server's memory and egress; the client fetching the one it chose
// keeps a sent GIF identical to any other attachment, stored as a file.

import (
	"errors"
	"net/http"
	"strings"

	"bloom/server/internal/gifs"
)

// gifSearchQueryLen caps the search term. It bounds nothing about the provider's
// work — a short term can be an expensive query — but it does stop the endpoint
// being handed a paragraph, and it keeps the term inside what the provider's own
// limit would accept anyway.
const gifSearchQueryLen = 100

// gifSearch returns search results for a provider-supplied GIF.
//
// The 404 for an unconfigured provider is the load-bearing decision here. An
// empty list would be a lie the client cannot act on: "no results" and "this
// deployment has no GIF provider" are different facts, and the client needs the
// second one to hide the tab rather than show a picker that always comes up
// empty and looks broken.
func (h *Handlers) gifSearch(w http.ResponseWriter, r *http.Request) {
	if h.deps.Gifs == nil {
		// No service wired at all is the same answer as no provider configured:
		// this deployment does not offer the feature. The distinction is a wiring
		// bug, not something a caller can act on differently.
		writeError(w, http.StatusNotFound, "gif search is not configured")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "q is required")
		return
	}
	if len(q) > gifSearchQueryLen {
		q = q[:gifSearchQueryLen]
	}
	results, err := h.deps.Gifs.Search(r.Context(), q)
	if err != nil {
		switch {
		case errors.Is(err, gifs.ErrNotConfigured):
			writeError(w, http.StatusNotFound, "gif search is not configured")
		case errors.Is(err, gifs.ErrQueryRequired):
			writeError(w, http.StatusBadRequest, "q is required")
		default:
			// A provider that is down or rate-limiting us is a 502, and the
			// message is deliberately generic: the provider's own error text can
			// name its internals, and the caller has no way to act on it.
			writeError(w, http.StatusBadGateway, "gif search failed")
		}
		return
	}
	if results == nil {
		// An empty JSON array, never null. The client iterates the result without
		// a guard, and "no matches" is a normal answer rather than an absence.
		results = []gifs.Result{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}
