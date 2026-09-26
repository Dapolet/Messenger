package httpserver

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"morse/server/internal/folders"
	"morse/server/internal/rpc"
	"morse/server/internal/store"
)

// foldersList returns the user's folders (tab-bar order) with resolved chat ids.
func (h *Handlers) foldersList(w http.ResponseWriter, r *http.Request) {
	list, err := h.deps.Folders.List(r.Context(), h.userID(r))
	if err != nil {
		slog.Warn("folders: list", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list folders")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": list})
}

// foldersCreate inserts a new folder at the end of the tab bar.
func (h *Handlers) foldersCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string             `json:"name"`
		Filter store.FolderFilter `json:"filter"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	dto, err := h.deps.Folders.Create(r.Context(), h.userID(r), body.Name, body.Filter)
	if err != nil {
		h.folderErr(w, err)
		return
	}
	h.broadcastFolders(r, h.userID(r))
	writeJSON(w, http.StatusCreated, dto)
}

// foldersUpdate applies a partial update (name and/or filter) to a folder.
func (h *Handlers) foldersUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   *string             `json:"name"`
		Filter *store.FolderFilter `json:"filter"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	userID := h.userID(r)
	folderID := chi.URLParam(r, "id")

	current, err := h.deps.Folders.Get(r.Context(), userID, folderID)
	if err != nil {
		h.folderErr(w, err)
		return
	}
	name, filter := current.Name, current.Filter
	if body.Name != nil {
		name = *body.Name
	}
	if body.Filter != nil {
		filter = *body.Filter
	}
	dto, err := h.deps.Folders.Update(r.Context(), userID, folderID, name, filter)
	if err != nil {
		h.folderErr(w, err)
		return
	}
	h.broadcastFolders(r, userID)
	writeJSON(w, http.StatusOK, dto)
}

// foldersReorder rewrites the tab-bar order from a full list of the user's folder ids.
func (h *Handlers) foldersReorder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FolderIDs []string `json:"folder_ids"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if err := h.deps.Folders.Reorder(r.Context(), h.userID(r), body.FolderIDs); err != nil {
		h.folderErr(w, err)
		return
	}
	h.broadcastFolders(r, h.userID(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// foldersDelete removes a folder.
func (h *Handlers) foldersDelete(w http.ResponseWriter, r *http.Request) {
	userID := h.userID(r)
	if err := h.deps.Folders.Delete(r.Context(), userID, chi.URLParam(r, "id")); err != nil {
		h.folderErr(w, err)
		return
	}
	h.broadcastFolders(r, userID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handlers) folderErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, folders.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid folder")
	case errors.Is(err, folders.ErrNotFound):
		writeError(w, http.StatusNotFound, "folder not found")
	default:
		slog.Warn("folder op failed", "err", err)
		writeError(w, http.StatusInternalServerError, "folder operation failed")
	}
}

// broadcastFolders pings the user's other devices that their folder list
// changed; clients refetch GET /v1/folders for the authoritative state.
func (h *Handlers) broadcastFolders(r *http.Request, userID string) {
	_ = h.deps.Gateway.PublishUser(r.Context(), userID, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_FoldersUpdated{FoldersUpdated: &rpc.FoldersUpdated{}},
	})
}

// broadcastChats pings the user's other devices that the chat list changed
// (e.g. Saved Messages was just created); clients refetch GET /v1/chats for the
// authoritative state.
func (h *Handlers) broadcastChats(r *http.Request, userID string) {
	_ = h.deps.Gateway.PublishUser(r.Context(), userID, &rpc.ServerEnvelope{
		Msg: &rpc.ServerEnvelope_ChatsUpdated{ChatsUpdated: &rpc.ChatsUpdated{}},
	})
}
