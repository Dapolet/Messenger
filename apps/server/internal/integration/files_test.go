//go:build integration

package integration

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"io"
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/files"
	"morse/server/internal/messages"
	"morse/server/internal/rpc"
	"morse/server/internal/store"
)

// requireFiles skips media tests unless MinIO is reachable.
func (e *testEnv) requireFiles(t *testing.T) {
	t.Helper()
	if e.files == nil {
		t.Skip("MinIO unreachable: media integration tests need docker compose up -d")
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
