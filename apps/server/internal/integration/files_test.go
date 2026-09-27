//go:build integration

package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/files"
	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

// requireFiles skips media tests unless MinIO is reachable.
func (e *testEnv) requireFiles(t *testing.T) {
	t.Helper()
	if e.files == nil {
		if os.Getenv("BLOOM_SKIP_WITHOUT_INFRA") == "1" {
			t.Skip("MinIO unreachable: media integration tests need docker compose up -d")
		}
		t.Fatalf("MinIO unreachable: media integration tests need docker compose up -d " +
			"(set BLOOM_SKIP_WITHOUT_INFRA=1 to skip instead of failing)")
	}
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	if err := png.Encode(buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func mediaReq(chatID, clientID, fileID, caption string) *rpc.SendMessage {
	return &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: clientID,
		Content: &rpc.MessageContent{
			Type: &rpc.MessageContent_Media{
				Media: &rpc.MediaContent{File: &rpc.File{Id: fileID}, Caption: caption},
			},
		},
	}
}

func TestFileUploadDownloadAndMediaSend(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	payload := pngBytes(t)

	// AutoKind: photo derived from the sniffed image header, name sanitized.
	up, err := env.files.Upload(ctx, a.ID, files.UploadInput{
		Name: "../tiny.png", MIME: "image/png", AutoKind: true,
		Size: int64(len(payload)), Body: bytes.NewReader(payload),
	})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if up.Kind != rpc.MediaKind_MEDIA_KIND_PHOTO || up.Name != "tiny.png" {
		t.Fatalf("upload kind/name = %v/%q, want photo/tiny.png", up.Kind, up.Name)
	}
	if up.Width == nil || *up.Width != 1 || up.Height == nil || *up.Height != 1 {
		t.Fatalf("upload dims = %v/%v, want 1x1", up.Width, up.Height)
	}
	if up.Size != uint64(len(payload)) || len(up.Sha256) != 64 {
		t.Fatalf("upload size/sha = %d/%q", up.Size, up.Sha256)
	}

	// Store ownership: owner reads the row, others do not.
	if _, err := env.db.FileByID(ctx, up.Id); err != nil {
		t.Fatalf("FileByID(owner): %v", err)
	}
	if _, err := env.db.FileOwnedBy(ctx, up.Id, b.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("FileOwnedBy(outsider) = %v, want ErrNotFound", err)
	}
	// file_accessible: owner yes, non-participant no.
	if ok, err := env.db.FileAccessible(ctx, up.Id, a.ID); err != nil || !ok {
		t.Fatalf("FileAccessible(owner) = %v,%v want true", ok, err)
	}
	if ok, err := env.db.FileAccessible(ctx, up.Id, b.ID); err != nil || ok {
		t.Fatalf("FileAccessible(outsider) = %v,%v want false", ok, err)
	}
	// Before the file is referenced in a shared thread, only the owner streams.
	if _, _, err := env.files.Download(ctx, b.ID, up.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download(outsider before share) = %v, want ErrForbidden", err)
	}

	// A media message references the file; the participant becomes authorized.
	msg, created, err := env.messages.Send(ctx, a.ID, mediaReq(chatID, uuid.NewString(), up.Id, "look"))
	if err != nil || !created {
		t.Fatalf("Send media: created=%v err=%v", created, err)
	}
	if msg.Kind != rpc.MessageKind_MESSAGE_KIND_MEDIA || msg.Content.GetMedia().GetFile().GetId() != up.Id {
		t.Fatalf("stored media message wrong: %+v", msg)
	}
	if ok, err := env.db.FileAccessible(ctx, up.Id, b.ID); err != nil || !ok {
		t.Fatalf("FileAccessible(participant) = %v,%v want true", ok, err)
	}

	// Owner and participant can stream the exact bytes back.
	row, rc, err := env.files.Download(ctx, b.ID, up.Id)
	if err != nil {
		t.Fatalf("Download(participant): %v", err)
	}
	gotBytes, rerr := io.ReadAll(rc)
	rc.Close()
	if rerr != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("participant download bytes mismatch (err=%v)", rerr)
	}
	if row.Size != int64(len(payload)) || row.MIME != "image/png" {
		t.Fatalf("download info = %d/%q", row.Size, row.MIME)
	}
	if _, _, err := env.files.Download(ctx, a.ID, up.Id); err != nil {
		t.Fatalf("Download(owner): %v", err)
	}
	// A stranger outside the thread is still refused; unknown ids 404.
	if _, _, err := env.files.Download(ctx, c.ID, up.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download(outsider) = %v, want ErrForbidden", err)
	}
	if _, _, err := env.files.Download(ctx, a.ID, uuid.NewString()); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Download(unknown) = %v, want ErrNotFound", err)
	}

	// Only the uploader may first reference a file; nonexistent ids rejected.
	if _, _, err := env.messages.Send(ctx, b.ID, mediaReq(chatID, uuid.NewString(), up.Id, "not mine")); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Send(other's file) = %v, want ErrNotFound", err)
	}
	if _, _, err := env.messages.Send(ctx, a.ID, mediaReq(chatID, uuid.NewString(), uuid.NewString(), "?")); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Send(unknown file) = %v, want ErrNotFound", err)
	}

	// Edits keep the content case: caption-only works, switching the file id
	// is rejected.
	cap2 := &rpc.MessageContent{Type: &rpc.MessageContent_Media{Media: &rpc.MediaContent{File: &rpc.File{Id: up.Id}, Caption: "look 2"}}}
	em, err := env.messages.Edit(ctx, a.ID, chatID, msg.Id, cap2)
	if err != nil {
		t.Fatalf("Edit caption: %v", err)
	}
	if em.Kind != rpc.MessageKind_MESSAGE_KIND_MEDIA || em.Content.GetMedia().GetFile().GetId() != up.Id || em.Content.GetMedia().GetCaption() != "look 2" {
		t.Fatalf("edited media wrong: %+v", em.Content)
	}
	if _, err := env.messages.Edit(ctx, a.ID, chatID, msg.Id, &rpc.MessageContent{Type: &rpc.MessageContent_Media{Media: &rpc.MediaContent{File: &rpc.File{Id: uuid.NewString()}}}}); !errors.Is(err, messages.ErrInvalid) {
		t.Fatalf("Edit(file switch) = %v, want ErrInvalid", err)
	}
}

func TestFileUploadRejectsOversizeAndEmpty(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a := env.newUser(t)

	if _, err := env.files.Upload(ctx, a.ID, files.UploadInput{Name: "empty", Size: 0, Body: bytes.NewReader(nil)}); !errors.Is(err, files.ErrTooLarge) {
		t.Fatalf("empty upload = %v, want ErrTooLarge", err)
	}
	if _, err := env.files.Upload(ctx, a.ID, files.UploadInput{Name: "large", Size: 30 << 20, Body: bytes.NewReader(make([]byte, 32))}); !errors.Is(err, files.ErrTooLarge) {
		t.Fatalf("oversize upload = %v, want ErrTooLarge", err)
	}
}

func TestFileThumbnailLifecycle(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	payload := pngBytes(t)

	up, err := env.files.Upload(ctx, a.ID, files.UploadInput{
		Name: "photo.png", MIME: "image/png", Kind: rpc.MediaKind_MEDIA_KIND_PHOTO,
		Size: int64(len(payload)), Body: bytes.NewReader(payload),
	})
	if err != nil {
		t.Fatalf("Upload photo: %v", err)
	}
	thumb, err := env.files.Upload(ctx, a.ID, files.UploadInput{
		Name: "t.png", MIME: "image/png", Size: int64(len(payload)), Body: bytes.NewReader(payload), IsThumb: true,
	})
	if err != nil {
		t.Fatalf("Upload thumb: %v", err)
	}
	// A thumb must never be usable as standalone message media (the messages
	// resolver surfaces any rejection as "not found").
	if _, _, err := env.messages.Send(ctx, a.ID, mediaReq(chatID, uuid.NewString(), thumb.Id, "t")); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Send(thumb) = %v, want ErrNotFound", err)
	}

	// Link, then the parent carries a thumbnail_file_id.
	linked, err := env.files.LinkThumbnail(ctx, a.ID, up.Id, thumb.Id)
	if err != nil {
		t.Fatalf("LinkThumbnail: %v", err)
	}
	if linked.ThumbnailOf == nil || *linked.ThumbnailOf != thumb.Id {
		t.Fatalf("linked thumbnail = %v, want %s", linked.ThumbnailOf, thumb.Id)
	}
	row, err := env.db.FileByID(ctx, up.Id)
	if err != nil || row.ThumbnailOf == nil || *row.ThumbnailOf != thumb.Id {
		t.Fatalf("stored thumbnail_of = %v/%v, want %s", row, err, thumb.Id)
	}
	up, err = env.files.Resolve(ctx, a.ID, up.Id)
	if err != nil || up.GetThumbnailFileId() != thumb.Id {
		t.Fatalf("Resolve thumbnail_file_id = %v/%v, want %s", up, err, thumb.Id)
	}

	// Assertions: double-link and cross-user link are refused.
	if _, err := env.files.LinkThumbnail(ctx, a.ID, up.Id, thumb.Id); !errors.Is(err, files.ErrInvalid) {
		t.Fatalf("double link = %v, want ErrInvalid", err)
	}
	if _, err := env.files.LinkThumbnail(ctx, b.ID, up.Id, thumb.Id); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("cross-user link = %v, want ErrNotFound", err)
	}
	if _, err := env.files.LinkThumbnail(ctx, a.ID, thumb.Id, thumb.Id); !errors.Is(err, files.ErrInvalid) {
		t.Fatalf("self link = %v, want ErrInvalid", err)
	}

	// Once the photo is shared in a thread, participants download the thumb via
	// its own id (file_accessible walks thumbnail_of to the shared parent).
	msg, _, err := env.messages.Send(ctx, a.ID, mediaReq(chatID, uuid.NewString(), up.Id, ""))
	if err != nil {
		t.Fatalf("Send shared photo: %v", err)
	}
	if _, rc, err := env.files.Download(ctx, b.ID, thumb.Id); err != nil {
		t.Fatalf("Download(thumb as participant) = %v", err)
	} else {
		got, rerr := io.ReadAll(rc)
		rc.Close()
		if rerr != nil || !bytes.Equal(got, payload) {
			t.Fatalf("thumb bytes mismatch (err=%v)", rerr)
		}
	}
	if _, _, err := env.files.Download(ctx, a.ID, thumb.Id); err != nil {
		t.Fatalf("Download(thumb as owner) = %v", err)
	}
	_ = msg
}

func TestFileChunkedUpload(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	// 6 MiB → a full 5 MiB part (S3's minimum) plus a 1 MiB tail; this is way
	// above the single-part sniff path.
	payload := bytes.Repeat([]byte{0xab, 0x11}, (6<<20)/2)
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	// A completed chunked upload carries the client-computed sha256, so the
	// recorded digest matches what the local pipeline produced.
	sess, err := env.files.InitUpload(ctx, a.ID, rpc.MediaKind_MEDIA_KIND_PHOTO, "movie.png", "image/png", int64(len(payload)))
	if err != nil {
		t.Fatalf("InitUpload: %v", err)
	}
	if sess.ID == "" || sess.Size != int64(len(payload)) {
		t.Fatalf("session = %+v", sess)
	}
	half := 5 << 20 // S3 min part size; the trailing 1 MiB is the final part
	parts := [][]byte{payload[:half], payload[half:]}
	for i, p := range parts {
		etag, err := env.files.UploadPart(ctx, a.ID, sess.ID, i+1, int64(len(p)), bytes.NewReader(p))
		if err != nil || etag == "" {
			t.Fatalf("UploadPart(%d) = %q/%v", i+1, etag, err)
		}
		// Same part number re-upload must be accepted (resume path).
		if _, err := env.files.UploadPart(ctx, a.ID, sess.ID, i+1, int64(len(p)), bytes.NewReader(p)); err != nil {
			t.Fatalf("UploadPart(%d) retry: %v", i+1, err)
		}
	}

	f, err := env.files.CompleteUpload(ctx, a.ID, sess.ID, sumHex)
	if err != nil {
		t.Fatalf("CompleteUpload: %v", err)
	}
	if f.Id != sess.ID || f.Kind != rpc.MediaKind_MEDIA_KIND_PHOTO || f.Sha256 != sumHex || f.GetThumbnailFileId() != "" {
		t.Fatalf("completed file = %+v", f)
	}

	// The participant inside the thread streams the exact original bytes.
	_, _, err = env.messages.Send(ctx, a.ID, mediaReq(chatID, uuid.NewString(), f.Id, ""))
	if err != nil {
		t.Fatalf("Send chunked media: %v", err)
	}
	row, rc, err := env.files.Download(ctx, b.ID, f.Id)
	if err != nil {
		t.Fatalf("Download(chunked): %v", err)
	}
	got, rerr := io.ReadAll(rc)
	rc.Close()
	if rerr != nil || !bytes.Equal(got, payload) {
		t.Fatalf("chunked bytes mismatch (err=%v)", rerr)
	}
	if row.SHA256 != sumHex || row.Kind != store.FileKindPhoto {
		t.Fatalf("chunked row = %+v", row)
	}

	// Abort: an abandoned session is unreachable afterward and its S3 parts
	// are dropped with it.
	sess2, err := env.files.InitUpload(ctx, a.ID, rpc.MediaKind_MEDIA_KIND_FILE, "x.bin", "application/octet-stream", 4)
	if err != nil {
		t.Fatalf("InitUpload(abort): %v", err)
	}
	if _, err := env.files.UploadPart(ctx, a.ID, sess2.ID, 1, 4, bytes.NewReader([]byte{1, 2, 3, 4})); err != nil {
		t.Fatalf("UploadPart(abort): %v", err)
	}
	if err := env.files.AbortUpload(ctx, a.ID, sess2.ID); err != nil {
		t.Fatalf("AbortUpload: %v", err)
	}
	if _, err := env.files.UploadPart(ctx, a.ID, sess2.ID, 2, 4, bytes.NewReader([]byte{5, 6, 7, 8})); !errors.Is(err, files.ErrUploadNotFound) {
		t.Fatalf("UploadPart(after abort) = %v, want ErrUploadNotFound", err)
	}
	if err := env.files.AbortUpload(ctx, a.ID, sess2.ID); !errors.Is(err, files.ErrUploadNotFound) {
		t.Fatalf("AbortUpload(again) = %v, want ErrUploadNotFound", err)
	}

	// Bad completions abort-or-reject without rows: parts already consumed, an
	// unknown session 404s, wrong sha is rejected up front.
	if _, err := env.files.CompleteUpload(ctx, a.ID, sess.ID, sumHex); !errors.Is(err, files.ErrUploadNotFound) {
		t.Fatalf("CompleteUpload(second time) = %v, want ErrUploadNotFound", err)
	}
	if _, err := env.files.CompleteUpload(ctx, a.ID, sess.ID, "nope"); !errors.Is(err, files.ErrUploadNotFound) {
		t.Fatalf("CompleteUpload(bad sha, consumed) = %v, want ErrUploadNotFound", err)
	}
}
