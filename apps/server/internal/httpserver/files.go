package httpserver

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"bloom/server/internal/files"
	"bloom/server/internal/rpc"
)

// fileUpload ingests a multipart attachment into object storage and returns
// its metadata. Fields: "file" (required), optional "kind" (photo|audio|
// video|file|auto, default auto derives photo for image/* and audio for
// audio/* payloads.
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

	kind, auto, isThumb := parseUploadKind(r.FormValue("kind"))

	out, err := h.deps.Files.Upload(r.Context(), h.userID(r), files.UploadInput{
		Name:     header.Filename,
		MIME:     header.Header.Get("Content-Type"),
		Kind:     kind,
		AutoKind: auto,
		Size:     header.Size,
		Body:     file,
		IsThumb:  isThumb,
	})
	switch {
	case errors.Is(err, files.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	case errors.Is(err, files.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid upload")
		return
	case isUploadThrottled(err):
		writeUploadThrottled(w, err)
		return
	case err != nil:
		slog.Warn("file upload failed", "err", err)
		writeError(w, http.StatusInternalServerError, "upload failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"file": pbJSON(out)})
}

// isUploadThrottled reports whether err is the per-user upload-session refusal.
func isUploadThrottled(err error) bool { return errors.Is(err, files.ErrUploadRateLimited) }

// writeUploadThrottled answers a refused upload with 429 and a Retry-After.
//
// The duration rides in the typed error rather than being recomputed here,
// because the limiter knows when the next slot actually frees and a handler
// guessing would have the client retry into another refusal. The +1 second is
// deliberate: Retry-After is an integer, and truncating a 0.4s wait to 0 would
// invite an immediate retry that is certain to fail.
func writeUploadThrottled(w http.ResponseWriter, err error) {
	wait := time.Minute
	var throttle *files.UploadThrottleError
	if errors.As(err, &throttle) && throttle.RetryAfter > 0 {
		wait = throttle.RetryAfter
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	writeError(w, http.StatusTooManyRequests, "too many uploads")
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

func (h *Handlers) fileLinkThumbnail(w http.ResponseWriter, r *http.Request) {
	parentID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(parentID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid file id")
		return
	}
	var body struct {
		ThumbnailFileID string `json:"thumbnail_file_id"`
	}
	if err := decodeJSON(r, &body); err != nil || body.ThumbnailFileID == "" {
		writeError(w, http.StatusBadRequest, "thumbnail_file_id required")
		return
	}
	if _, err := uuid.Parse(body.ThumbnailFileID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid thumbnail file id")
		return
	}
	row, err := h.deps.Files.LinkThumbnail(r.Context(), h.userID(r), parentID, body.ThumbnailFileID)
	switch {
	case errors.Is(err, files.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid thumbnail link")
		return
	case errors.Is(err, files.ErrNotFound):
		writeError(w, http.StatusNotFound, "file not found")
		return
	case err != nil:
		slog.Warn("link thumbnail failed", "err", err)
		writeError(w, http.StatusInternalServerError, "link failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"file": pbJSON(files.ToProto(row))})
}

func parseUploadKind(v string) (rpc.MediaKind, bool, bool) {
	switch strings.ToLower(v) {
	case "photo":
		return rpc.MediaKind_MEDIA_KIND_PHOTO, false, false
	case "audio":
		return rpc.MediaKind_MEDIA_KIND_AUDIO, false, false
	case "video":
		return rpc.MediaKind_MEDIA_KIND_VIDEO, false, false
	case "file":
		return rpc.MediaKind_MEDIA_KIND_FILE, false, false
	case "thumb":
		return rpc.MediaKind_MEDIA_KIND_PHOTO, false, true
	default:
		return rpc.MediaKind_MEDIA_KIND_FILE, true, false // derive from MIME
	}
}
