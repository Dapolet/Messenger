package files

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
	"bloom/server/internal/storage"
	"bloom/server/internal/store"
)

// Chunked upload constants.
const (
	// MaxParts mirrors the S3 hard limit (10k) kept low to bound state. It is
	// exported because handlers validate the part number up front.
	MaxParts = 1000
	// maxPartSize guards each PUT body from unbounded buffering; the client
	// streams 4 MiB parts.
	maxPartSize = 16 << 20
	// sessionIdleTTL is how long an upload session survives without activity.
	sessionIdleTTL = 30 * time.Minute
)

var (
	ErrUploadNotFound = errors.New("files: upload session not found")
	ErrUploadInactive = errors.New("files: upload session is not active")
)

// UploadSession is the server-side record of one resumable chunked upload. It
// lives only in memory (bounded by sessionIdleTTL); the S3 multipart upload it
// fronts is the durable artifact. A session is created via InitUpload, fed
// parts through UploadPart, and either completed (CompleteUpload, creating the
// file row) or abandoned (AbortUpload).
type UploadSession struct {
	ID        string // public session id (uuid)
	OwnerID   string
	Key       string // object storage key: owner/sessionID
	Name      string
	MIME      string
	Kind      rpc.MediaKind
	Size      int64
	UploadID  string         // S3 multipart upload id
	Parts     map[int]string // part number -> S3 etag
	Uploaded  int64          // bytes acknowledged so far
	CreatedAt time.Time
	LastUsed  time.Time
}

// InitUpload starts a resumable chunked upload for ownerID and returns the
// session handle. Unlike Upload it expects an explicit rpc kind (the client
// knows the payload type); thumbnails are too small to ever need chunking.
func (s *Service) InitUpload(ctx context.Context, ownerID string, kind rpc.MediaKind, name, mime string, size int64) (*UploadSession, error) {
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner required", ErrInvalid)
	}
	if size <= 0 || size > s.maxBytes {
		return nil, ErrTooLarge
	}
	// Before CreateMultipartUpload, so a refused session does not leave an
	// orphaned multipart upload in the bucket.
	if err := s.allowUploadSession(ctx, ownerID); err != nil {
		return nil, err
	}
	switch kind {
	case rpc.MediaKind_MEDIA_KIND_PHOTO,
		rpc.MediaKind_MEDIA_KIND_FILE,
		rpc.MediaKind_MEDIA_KIND_AUDIO,
		rpc.MediaKind_MEDIA_KIND_VIDEO:
	default:
		return nil, fmt.Errorf("%w: kind must be photo, file, audio or video", ErrInvalid)
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	id := uuid.NewString()
	sess := &UploadSession{
		ID:        id,
		OwnerID:   ownerID,
		Key:       ownerID + "/" + id,
		Name:      sanitizeName(name),
		MIME:      mime,
		Kind:      kind,
		Size:      size,
		Parts:     make(map[int]string),
		CreatedAt: time.Now(),
		LastUsed:  time.Now(),
	}
	uploadID, err := s.objs.CreateMultipartUpload(ctx, sess.Key, mime)
	if err != nil {
		return nil, err
	}
	sess.UploadID = uploadID
	s.sessions.put(sess)
	s.sessions.startSweeper()
	return sess, nil
}

// UploadPart streams exactly one part (numbered from 1) into the session's S3
// multipart upload. Same part numbers are idempotent (re-upload after a drop
// simply overwrites that part), which is what makes the flow resumable.
func (s *Service) UploadPart(ctx context.Context, ownerID, sessionID string, partNumber int, size int64, body io.Reader) (string, error) {
	sess, err := s.sessions.active(ownerID, sessionID)
	if err != nil {
		return "", err
	}
	if partNumber < 1 || partNumber > MaxParts {
		return "", fmt.Errorf("%w: part number out of range", ErrInvalid)
	}
	if size <= 0 {
		return "", fmt.Errorf("%w: part must be non-empty", ErrInvalid)
	}
	if size > maxPartSize {
		return "", fmt.Errorf("%w: part exceeds the maximum size", ErrTooLarge)
	}
	if sess.Uploaded+size > s.maxBytes {
		return "", ErrTooLarge
	}
	etag, err := s.objs.UploadPart(ctx, sess.Key, sess.UploadID, partNumber, size, body)
	if err != nil {
		return "", err
	}
	s.sessions.record(sessionID, partNumber, size, etag)
	return etag, nil
}

// CompleteUpload validates the assembled parts (contiguous numbering, total
// size matches the declared file size), commits the S3 multipart upload and
// creates the file row. The sha256 here is client-provided: computing it
// server-side would require re-reading the completed object, so the upload
// pipeline hashes the payload locally (WebCrypto) and hands it over.
func (s *Service) CompleteUpload(ctx context.Context, ownerID, sessionID, shaHex string) (*rpc.File, error) {
	sess, err := s.sessions.active(ownerID, sessionID)
	if err != nil {
		return nil, err
	}
	shaHex = strings.TrimSpace(strings.ToLower(shaHex))
	if len(shaHex) != 64 {
		return nil, fmt.Errorf("%w: sha256 must be 64 hex chars", ErrInvalid)
	}
	if _, err := hex.DecodeString(shaHex); err != nil {
		return nil, fmt.Errorf("%w: sha256 must be hex", ErrInvalid)
	}

	numbers := make([]int, 0, len(sess.Parts))
	total := int64(0)
	for n := range sess.Parts {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	if len(numbers) == 0 || numbers[0] != 1 {
		return nil, fmt.Errorf("%w: upload has no parts", ErrInvalid)
	}
	for i, n := range numbers {
		if i+1 != n { // contiguous from 1
			return nil, fmt.Errorf("%w: parts are not contiguous", ErrInvalid)
		}
	}
	total = sess.Uploaded
	if total != sess.Size {
		return nil, fmt.Errorf("%w: uploaded bytes differ from declared size", ErrInvalid)
	}

	parts := make([]storage.MultipartPart, len(numbers))
	for i, n := range numbers {
		parts[i] = storage.MultipartPart{Number: n, ETag: sess.Parts[n]}
	}
	if err := s.objs.CompleteMultipartUpload(ctx, sess.Key, sess.UploadID, parts); err != nil {
		return nil, err
	}

	row, err := s.db.CreateFile(ctx, &store.FileRow{
		ID:         sess.ID,
		OwnerID:    sess.OwnerID,
		Kind:       storeKind(sess.Kind),
		Name:       sess.Name,
		MIME:       sess.MIME,
		Size:       sess.Size,
		SHA256:     shaHex,
		StorageKey: sess.Key,
	})
	if err != nil {
		// The object is committed but the row is missing; drop the object so
		// the file never floats unattributed.
		_ = s.objs.Remove(ctx, sess.Key)
		s.sessions.remove(sessionID)
		return nil, err
	}
	s.sessions.remove(sessionID)
	return ToProto(row), nil
}

// AbortUpload discards a session and tells S3 to drop its stored parts.
func (s *Service) AbortUpload(ctx context.Context, ownerID, sessionID string) error {
	sess, err := s.sessions.active(ownerID, sessionID)
	if err != nil {
		return err
	}
	s.sessions.remove(sessionID)
	if err := s.objs.AbortMultipartUpload(ctx, sess.Key, sess.UploadID); err != nil {
		return err
	}
	return nil
}

// ---- session registry ------------------------------------------------------

type sessionRegistry struct {
	mu        sync.Mutex
	sessions  map[string]*UploadSession
	abort     func(context.Context, *UploadSession) error
	sweepOnce sync.Once
	stopped   chan struct{}
}

func newSessionRegistry(abort func(context.Context, *UploadSession) error) *sessionRegistry {
	if abort == nil {
		abort = func(context.Context, *UploadSession) error { return nil }
	}
	return &sessionRegistry{sessions: make(map[string]*UploadSession), abort: abort}
}

func (r *sessionRegistry) put(s *UploadSession) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[s.ID] = s
}

func (r *sessionRegistry) get(sessionID string) (*UploadSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[sessionID]
	if !ok {
		return nil, false
	}
	return s, true
}

func (r *sessionRegistry) remove(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, sessionID)
}

// active returns the session if it exists, belongs to ownerID and is not
// expired; nil/error otherwise.
func (r *sessionRegistry) active(ownerID, sessionID string) (*UploadSession, error) {
	s, ok := r.get(sessionID)
	if !ok {
		return nil, ErrUploadNotFound
	}
	if s.OwnerID != ownerID {
		return nil, ErrUploadNotFound
	}
	if time.Since(s.LastUsed) > sessionIdleTTL {
		return nil, ErrUploadInactive
	}
	return s, nil
}

func (r *sessionRegistry) record(sessionID string, partNumber int, size int64, etag string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.sessions[sessionID]
	if s == nil {
		return
	}
	if _, exists := s.Parts[partNumber]; !exists {
		s.Uploaded += size
	}
	s.Parts[partNumber] = etag
	s.LastUsed = time.Now()
}

// startSweeper launches a background goroutine (once) that aborts sessions
// idle past sessionIdleTTL so orphaned in-memory state and S3 parts never
// accumulate.
func (r *sessionRegistry) startSweeper() {
	r.sweepOnce.Do(func() {
		r.stopped = make(chan struct{})
		go func() {
			t := time.NewTicker(5 * time.Minute)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					r.sweep()
				case <-r.stopped:
					return
				}
			}
		}()
	})
}

func (r *sessionRegistry) sweep() {
	r.mu.Lock()
	expired := make([]*UploadSession, 0, 4)
	for id, s := range r.sessions {
		if time.Since(s.LastUsed) > sessionIdleTTL {
			expired = append(expired, s)
			delete(r.sessions, id)
		}
	}
	r.mu.Unlock()
	for _, s := range expired {
		slog.Info("files: expiring idle upload session", "session", s.ID, "key", s.Key)
		if err := r.abort(context.Background(), s); err != nil {
			slog.Warn("files: abort expired storage upload", "session", s.ID, "err", err)
		}
	}
}
