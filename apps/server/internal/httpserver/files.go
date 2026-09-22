package httpserver

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"morse/server/internal/files"
	"morse/server/internal/rpc"
)

// fileUpload ingests a multipart attachment into object storage and returns
// its metadata. Fields: "file" (required), optional "kind" (photo|file|auto,
// default auto derives photo for image/* payloads.
func (h *Handlers) fileUpload(w http.ResponseWriter, r *http.Request) {
	// Overspill allowance covers multipart boundary + name fields.
	r.Body = http.MaxBytesReader(w, r.Body, h.deps.Config.MaxUploadBytes+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		status := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "too large") {
			status = http.StatusRequestEntityTooLarge
		}
		writeError(w, status, "invalid upload")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "file field required")
		return
	}
	defer file.Close()

	kind, auto := parseUploadKind(r.FormValue("kind"))

	out, err := h.deps.Files.Upload(r.Context(), h.userID(r), files.UploadInput{
		Name:     header.Filename,
		MIME:     header.Header.Get("Content-Type"),
		Kind:     kind,
		AutoKind: auto,
		Size:     header.Size,
		Body:     file,
	})
	switch {
	case errors.Is(err, files.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	case errors.Is(err, files.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid upload")
		return
	case err != nil:
		slog.Warn("file upload failed", "err", err)
		writeError(w, http.StatusInternalServerError, "upload failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"file": pbJSON(out)})
}

func (h *Handlers) fileGet(w http.ResponseWriter, r *http.Request) {
	fileID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(fileID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid file id")
		return
	}
	row, body, err := h.deps.Files.Download(r.Context(), h.userID(r), fileID)
	switch {
	case errors.Is(err, files.ErrForbidden):
		writeError(w, http.StatusForbidden, "no permission")
		return
	case errors.Is(err, files.ErrNotFound):
		writeError(w, http.StatusNotFound, "file not found")
		return
	case err != nil:
		slog.Warn("file download failed", "err", err)
		writeError(w, http.StatusInternalServerError, "download failed")
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", row.MIME)
	w.Header().Set("Content-Length", strconv.FormatInt(row.Size, 10))
	w.Header().Set("Content-Disposition", "inline; filename*=UTF-8''"+url.PathEscape(row.Name))
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	_, _ = io.Copy(w, body)
}

func parseUploadKind(v string) (rpc.MediaKind, bool) {
	switch strings.ToLower(v) {
	case "photo":
		return rpc.MediaKind_MEDIA_KIND_PHOTO, false
	case "file":
		return rpc.MediaKind_MEDIA_KIND_FILE, false
	default:
		return rpc.MediaKind_MEDIA_KIND_FILE, true // derive from MIME
	}
}
