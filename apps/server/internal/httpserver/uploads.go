package httpserver

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"bloom/server/internal/files"
	"bloom/server/internal/rpc"
)

// uploadPartCap bounds each PUT part body. The client uploader sends 4 MiB
// parts and retries a part number on failure; any part above the cap is
// rejected before it buffers.
const uploadPartCap = int64(16 << 20)

// chunkedUploadInit POST /v1/files/upload starts a resumable chunked upload
// and returns its session id.
func (h *Handlers) chunkedUploadInit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
		MIME string `json:"mime"`
		Kind string `json:"kind"`
		Size int64  `json:"size"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid upload payload")
		return
	}
	kind, ok := rpcMediaKind(body.Kind)
	if !ok {
		writeError(w, http.StatusBadRequest, "kind must be photo, file, audio or video")
		return
	}
	sess, err := h.deps.Files.InitUpload(r.Context(), h.userID(r), kind, body.Name, body.MIME, body.Size)
	switch {
	case errors.Is(err, files.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file exceeds the upload limit")
		return
	case errors.Is(err, files.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid upload")
		return
	case isUploadThrottled(err):
		writeUploadThrottled(w, err)
		return
	case err != nil:
		slog.Warn("init chunked upload failed", "err", err)
		writeError(w, http.StatusInternalServerError, "init failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"upload_id": sess.ID, "size": sess.Size})
}

// chunkedUploadPart PUT /v1/files/upload/{uploadId}/parts/{n} streams one part
// into the S3 multipart upload. Content-Length is required (the client always
// sends it via XHR); a part number may be re-uploaded to resume.
func (h *Handlers) chunkedUploadPart(w http.ResponseWriter, r *http.Request) {
	uploadID := chi.URLParam(r, "uploadId")
	partNumber, err := strconv.Atoi(chi.URLParam(r, "partNumber"))
	if err != nil || partNumber < 1 || partNumber > files.MaxParts {
		writeError(w, http.StatusBadRequest, "invalid part number")
		return
	}
	if r.ContentLength < 0 {
		writeError(w, http.StatusLengthRequired, "Content-Length required")
		return
	}
	if r.ContentLength > uploadPartCap {
		writeError(w, http.StatusRequestEntityTooLarge, "part exceeds the maximum size")
		return
	}
	etag, err := h.deps.Files.UploadPart(r.Context(), h.userID(r), uploadID, partNumber, r.ContentLength, r.Body)
	switch {
	case errors.Is(err, files.ErrUploadNotFound), errors.Is(err, files.ErrUploadInactive):
		writeError(w, http.StatusNotFound, "upload session not found")
		return
	case errors.Is(err, files.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "part exceeds the maximum size")
		return
	case errors.Is(err, files.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid part")
		return
	case err != nil:
		slog.Warn("chunked upload part failed", "err", err)
		writeError(w, http.StatusInternalServerError, "part upload failed")
		return
	}
	_ = r.Body.Close()
	writeJSON(w, http.StatusOK, map[string]any{"part_number": partNumber, "etag": etag})
}

// chunkedUploadComplete POST /v1/files/upload/{uploadId}/complete commits the
// parts as a file row keyed by the session id. sha256 is the client-computed
// checksum of the full payload.
func (h *Handlers) chunkedUploadComplete(w http.ResponseWriter, r *http.Request) {
	uploadID := chi.URLParam(r, "uploadId")
	var body struct {
		SHA256 string `json:"sha256"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid completion payload")
		return
	}
	out, err := h.deps.Files.CompleteUpload(r.Context(), h.userID(r), uploadID, strings.TrimSpace(body.SHA256))
	switch {
	case errors.Is(err, files.ErrUploadNotFound), errors.Is(err, files.ErrUploadInactive):
		writeError(w, http.StatusNotFound, "upload session not found")
		return
	case errors.Is(err, files.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid upload state")
		return
	case err != nil:
		slog.Warn("complete chunked upload failed", "err", err)
		writeError(w, http.StatusInternalServerError, "completion failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"file": pbJSON(out)})
}

// chunkedUploadAbort DELETE /v1/files/upload/{uploadId} cancels an upload and
// discards its stored parts.
func (h *Handlers) chunkedUploadAbort(w http.ResponseWriter, r *http.Request) {
	uploadID := chi.URLParam(r, "uploadId")
	err := h.deps.Files.AbortUpload(r.Context(), h.userID(r), uploadID)
	switch {
	case errors.Is(err, files.ErrUploadNotFound), errors.Is(err, files.ErrUploadInactive):
		writeError(w, http.StatusNotFound, "upload session not found")
		return
	case err != nil:
		slog.Warn("abort chunked upload failed", "err", err)
		writeError(w, http.StatusInternalServerError, "abort failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rpcMediaKind maps the wire upload kind string to an rpc kind.
func rpcMediaKind(v string) (rpc.MediaKind, bool) {
	switch strings.ToLower(v) {
	case "photo":
		return rpc.MediaKind_MEDIA_KIND_PHOTO, true
	case "audio":
		return rpc.MediaKind_MEDIA_KIND_AUDIO, true
	case "video":
		return rpc.MediaKind_MEDIA_KIND_VIDEO, true
	case "file":
		return rpc.MediaKind_MEDIA_KIND_FILE, true
	default:
		return rpc.MediaKind_MEDIA_KIND_FILE, false
	}
}
