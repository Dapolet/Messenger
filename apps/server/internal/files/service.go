// Package files implements the attachment lifecycle: upload (validated ingest
// into object storage with checksum + image dimensions), authorized download,
// and metadata lookup for message sends. Files are immutable once uploaded.
package files

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	_ "golang.org/x/image/webp"

	"bloom/server/internal/rpc"
	"bloom/server/internal/storage"
	"bloom/server/internal/store"
)

var (
	ErrInvalid   = errors.New("files: invalid input")
	ErrTooLarge  = errors.New("files: file exceeds the upload limit")
	ErrNotFound  = errors.New("files: not found")
	ErrForbidden = errors.New("files: no permission to download")
)

const (
	maxNameLen = 255
	// sniffHead is how many leading bytes we read to detect content type and
	// image dimensions without buffering the whole body.
	sniffHead = 512
)

// Service validates and orchestrates attachment storage. objs is the object
// store; db owns the file metadata rows.
type Service struct {
	db       *store.DB
	objs     storage.Objects
	maxBytes int64
	sessions *sessionRegistry
}

func New(db *store.DB, objs storage.Objects, maxBytes int64) *Service {
	return &Service{
		db:       db,
		objs:     objs,
		maxBytes: maxBytes,
		sessions: newSessionRegistry(func(ctx context.Context, sess *UploadSession) error {
			return objs.AbortMultipartUpload(ctx, sess.Key, sess.UploadID)
		}),
	}
}

// UploadInput is a validated upload intent. Size must be the exact byte count
// of Body (it drives both the S3 put and the server-side transfer limit).
type UploadInput struct {
	// Name is the original filename; it is sanitized to a basename on ingest.
	Name string
	MIME string
	// Kind is MEDIA_KIND_FILE, MEDIA_KIND_PHOTO (rendered inline),
	// MEDIA_KIND_AUDIO or MEDIA_KIND_VIDEO. When AutoKind is set, Kind is
	// ignored and derived from the sniffed MIME.
	Kind     rpc.MediaKind
	AutoKind bool
	Size     int64
	Body     io.Reader
	// IsThumb marks the file as a self-uploaded preview JPEG. Thumb rows are
	// never valid as standalone message media; they only make sense linked to
	// a parent photo through LinkThumbnail. Their MIME must be an image type.
	IsThumb bool
}

// Upload streams the body to object storage while computing its sha256 and,
// for images, its dimensions. The DB row is written after the object lands;
// on row failure the object is deleted best-effort.
func (s *Service) Upload(ctx context.Context, ownerID string, in UploadInput) (*rpc.File, error) {
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner required", ErrInvalid)
	}
	if in.Size <= 0 || in.Size > s.maxBytes {
		return nil, ErrTooLarge
	}

	head := make([]byte, sniffHead)
	br := bufio.NewReader(in.Body)
	n, _ := io.ReadFull(br, head)
	head = head[:n]

	// The sniffed head was pulled out of the stream; prepend it back so the
	// full body is uploaded even when it is smaller than sniffHead.
	stream := io.MultiReader(bytes.NewReader(head), br)

	mime := in.MIME
	if mime == "" || mime == "application/octet-stream" {
		mime = http.DetectContentType(head)
	}
	kind := in.Kind
	if in.AutoKind {
		switch {
		case strings.HasPrefix(mime, "image/"):
			kind = rpc.MediaKind_MEDIA_KIND_PHOTO
		case strings.HasPrefix(mime, "audio/"):
			kind = rpc.MediaKind_MEDIA_KIND_AUDIO
		default:
			kind = rpc.MediaKind_MEDIA_KIND_FILE
		}
	}
	switch kind {
	case rpc.MediaKind_MEDIA_KIND_PHOTO,
		rpc.MediaKind_MEDIA_KIND_FILE,
		rpc.MediaKind_MEDIA_KIND_AUDIO,
		rpc.MediaKind_MEDIA_KIND_VIDEO:
	default:
		return nil, fmt.Errorf("%w: kind must be photo, file, audio or video", ErrInvalid)
	}
	if in.IsThumb && !strings.HasPrefix(mime, "image/") {
		return nil, fmt.Errorf("%w: thumbnails must be images", ErrInvalid)
	}

	var rowKind string
	if in.IsThumb {
		rowKind = store.FileKindThumb
	} else {
		rowKind = storeKind(kind)
	}

	var width, height *int32
	if kind == rpc.MediaKind_MEDIA_KIND_PHOTO || strings.HasPrefix(mime, "image/") {
		if w, h, ok := imageDimensions(head); ok {
			width, height = &w, &h
		}
	}

	id := uuid.NewString()
	key := ownerID + "/" + id

	hasher := sha256.New()
	tee := io.TeeReader(stream, hasher)
	if err := s.objs.Put(ctx, key, in.Size, mime, tee); err != nil {
		return nil, err
	}
	sum := hex.EncodeToString(hasher.Sum(nil))

	row, err := s.db.CreateFile(ctx, &store.FileRow{
		ID:         id,
		OwnerID:    ownerID,
		Kind:       rowKind,
		Name:       sanitizeName(in.Name),
		MIME:       mime,
		Size:       in.Size,
		SHA256:     sum,
		Width:      width,
		Height:     height,
		StorageKey: key,
	})
	if err != nil {
		// Best-effort cleanup of the orphaned object.
		_ = s.objs.Remove(ctx, key)
		return nil, err
	}
	return ToProto(row), nil
}

// Download resolves a file and, if the requester is allowed to see it, opens
// the underlying object for streaming. Unknown ids are 404, existing-but-
// unauthorized ones 403.
func (s *Service) Download(ctx context.Context, requesterID, fileID string) (*store.FileRow, io.ReadCloser, error) {
	row, err := s.db.FileByID(ctx, fileID)
	if err != nil {
		return nil, nil, ErrNotFound
	}
	ok, err := s.db.FileAccessible(ctx, fileID, requesterID)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, ErrForbidden
	}
	rc, _, err := s.objs.Open(ctx, row.StorageKey)
	if err != nil {
		return nil, nil, err
	}
	return row, rc, nil
}

// OwnedFile resolves a file that must exist and belong to ownerID. Used by the
// messages service to gate media sends (only the uploader may first reference
// an attachment).
func (s *Service) OwnedFile(ctx context.Context, ownerID, fileID string) (*store.FileRow, error) {
	row, err := s.db.FileOwnedBy(ctx, fileID, ownerID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	return row, err
}

// LinkThumbnail points parentID (a photo or video owned by the caller) at
// thumbID (a thumb the caller uploaded). Both must exist and belong to ownerID;
// the thumb must not already be linked elsewhere. Returns the updated parent
// row.
//
// The parent kind is restricted to the two that render inline and therefore
// want a preview before their bytes are fetched: photos, and round videos,
// whose poster frame is what a collapsed bubble shows. Other kinds get a
// filename chip, so a thumbnail would never be displayed.
func (s *Service) LinkThumbnail(ctx context.Context, ownerID, parentID, thumbID string) (*store.FileRow, error) {
	if parentID == thumbID {
		return nil, fmt.Errorf("%w: a file cannot be its own thumbnail", ErrInvalid)
	}
	parent, err := s.OwnedFile(ctx, ownerID, parentID)
	if err != nil {
		return nil, err
	}
	if parent.Kind != store.FileKindPhoto && parent.Kind != store.FileKindVideo {
		return nil, fmt.Errorf("%w: only photos and videos can have thumbnails", ErrInvalid)
	}
	if parent.ThumbnailOf != nil {
		return nil, fmt.Errorf("%w: photo already has a thumbnail", ErrInvalid)
	}
	thumb, err := s.OwnedFile(ctx, ownerID, thumbID)
	if err != nil {
		return nil, err
	}
	if thumb.Kind != store.FileKindThumb {
		return nil, fmt.Errorf("%w: thumbnail file must be kind thumb", ErrInvalid)
	}
	return s.db.LinkThumbnail(ctx, parentID, thumbID)
}

// Resolve implements messages.MediaResolver: authoritative File metadata for a
// media reference owned by ownerID. Thumb rows are not message media, so they
// are rejected here.
func (s *Service) Resolve(ctx context.Context, ownerID, fileID string) (*rpc.File, error) {
	row, err := s.OwnedFile(ctx, ownerID, fileID)
	if err != nil {
		return nil, err
	}
	if row.Kind == store.FileKindThumb {
		return nil, fmt.Errorf("%w: a thumbnail is not message media", ErrInvalid)
	}
	return ToProto(row), nil
}

// ToProto builds the authoritative wire File from a stored row.
func ToProto(row *store.FileRow) *rpc.File {
	f := &rpc.File{
		Id:     row.ID,
		Name:   row.Name,
		Mime:   row.MIME,
		Size:   uint64(row.Size),
		Sha256: row.SHA256,
	}
	switch row.Kind {
	case store.FileKindPhoto:
		f.Kind = rpc.MediaKind_MEDIA_KIND_PHOTO
	case store.FileKindAudio:
		f.Kind = rpc.MediaKind_MEDIA_KIND_AUDIO
	case store.FileKindVideo:
		f.Kind = rpc.MediaKind_MEDIA_KIND_VIDEO
	default:
		f.Kind = rpc.MediaKind_MEDIA_KIND_FILE
	}
	if row.Width != nil {
		v := uint32(*row.Width)
		f.Width = &v
	}
	if row.Height != nil {
		v := uint32(*row.Height)
		f.Height = &v
	}
	if row.ThumbnailOf != nil { // this row is the photo; link its preview
		f.ThumbnailFileId = row.ThumbnailOf
	}
	return f
}

func storeKind(k rpc.MediaKind) string {
	switch k {
	case rpc.MediaKind_MEDIA_KIND_PHOTO:
		return store.FileKindPhoto
	case rpc.MediaKind_MEDIA_KIND_AUDIO:
		return store.FileKindAudio
	case rpc.MediaKind_MEDIA_KIND_VIDEO:
		return store.FileKindVideo
	}
	return store.FileKindFile
}

func sanitizeName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == "/" || name == "" {
		name = "file"
	}
	if len(name) > maxNameLen {
		name = name[:maxNameLen]
	}
	return name
}

// imageDimensions decodes just the header of head to pull pixel dimensions.
// Returns ok=false for non-images or formats whose header is not captured in
// sniffHead bytes.
func imageDimensions(head []byte) (int32, int32, bool) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(head))
	if err != nil {
		return 0, 0, false
	}
	return int32(cfg.Width), int32(cfg.Height), true
}
