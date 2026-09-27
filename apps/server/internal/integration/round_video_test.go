//go:build integration

package integration

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/files"
	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
)

// videoReq builds a round-video send request. The client only ever sets the
// file id — the server re-resolves the authoritative File metadata on read, so
// nothing else in the payload can be trusted or needs to be filled in.
func videoReq(chatID, clientID, fileID string, durationMs uint32) *rpc.SendMessage {
	return &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: clientID,
		Content: &rpc.MessageContent{
			Type: &rpc.MessageContent_Video{
				Video: &rpc.VideoContent{File: &rpc.File{Id: fileID}, DurationMs: durationMs},
			},
		},
	}
}

// uploadVideo registers a small video-kind file owned by owner. The bytes are
// never decoded — only the header is sniffed, and a non-image header just
// leaves width/height unset, which is what a real webm does too.
func uploadVideo(t *testing.T, env *testEnv, ownerID, name string) *rpc.File {
	t.Helper()
	payload := bytes.Repeat([]byte{0x1a, 0x45, 0xdf, 0xa3}, 512)
	up, err := env.files.Upload(ctx, ownerID, files.UploadInput{
		Name: name, MIME: "video/webm", Kind: rpc.MediaKind_MEDIA_KIND_VIDEO,
		Size: int64(len(payload)), Body: bytes.NewReader(payload),
	})
	if err != nil {
		t.Fatalf("Upload video: %v", err)
	}
	return up
}

func TestVideoSendAndDelivery(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	video := uploadVideo(t, env, a.ID, "round.webm")

	msg, created, err := env.messages.Send(ctx, a.ID, videoReq(chatID, uuid.NewString(), video.Id, 4200))
	if err != nil || !created {
		t.Fatalf("Send video = %v (created=%v)", err, created)
	}
	if msg.GetContent().GetVideo().GetDurationMs() != 4200 {
		t.Fatalf("duration_ms = %d, want 4200", msg.GetContent().GetVideo().GetDurationMs())
	}
	if msg.GetContent().GetVideo().GetFile().GetKind() != rpc.MediaKind_MEDIA_KIND_VIDEO {
		t.Fatalf("file kind = %v, want VIDEO", msg.GetContent().GetVideo().GetFile().GetKind())
	}
	// The stored file name round-trips through the authoritative resolver, which
	// is what makes the widened search_tsv useful for videos.
	if msg.GetContent().GetVideo().GetFile().GetName() != "round.webm" {
		t.Fatalf("file name = %q, want round.webm", msg.GetContent().GetVideo().GetFile().GetName())
	}

	// The stored row kind is what the search kind filter matches on, and the wire
	// MessageKind is what the client switches on to pick a renderer. Both have to
	// know about video: without the mapping the row degrades to
	// MESSAGE_KIND_TEXT and the bubble would render as a text message.
	var kind string
	if err := env.db.Pool.QueryRow(ctx,
		`select kind from messages where id = $1`, msg.Id).Scan(&kind); err != nil {
		t.Fatalf("read row kind: %v", err)
	}
	if kind != "video" {
		t.Fatalf("messages.kind = %q, want video", kind)
	}
	if msg.GetKind() != rpc.MessageKind_MESSAGE_KIND_VIDEO {
		t.Fatalf("wire kind = %s, want MESSAGE_KIND_VIDEO", msg.GetKind())
	}

	// The recipient reads the video back out of the conversation and the file
	// resolves with its own metadata.
	page, _, err := env.messages.List(ctx, chatID, 1<<30, 50, b.ID)
	if err != nil {
		t.Fatalf("List as recipient: %v", err)
	}
	var found *rpc.Message
	for _, m := range page {
		if m.Id == msg.Id {
			found = m
		}
	}
	if found == nil || found.GetContent().GetVideo().GetDurationMs() != 4200 {
		t.Fatalf("recipient view = %+v, want the video with duration 4200", found)
	}
}

// TestVideoRecipientDownload is the load-bearing test for migration 0018:
// file_accessible enumerates the content shapes that can carry a file, and a
// new oneof variant is invisible to it until the migration teaches it. Without
// that, this download would be refused for a member of the very conversation
// holding the message.
func TestVideoRecipientDownload(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	video := uploadVideo(t, env, a.ID, "clip.webm")

	if _, _, err := env.messages.Send(ctx, a.ID, videoReq(chatID, uuid.NewString(), video.Id, 1200)); err != nil {
		t.Fatalf("Send video: %v", err)
	}

	// Outsider: not a member, so refused even though the id is known.
	if _, _, err := env.files.Download(ctx, c.ID, video.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download(outsider) = %v, want ErrForbidden", err)
	}
	// Owner and recipient both get the bytes.
	if _, rc, err := env.files.Download(ctx, a.ID, video.Id); err != nil {
		t.Fatalf("Download(owner) = %v", err)
	} else {
		io.Copy(io.Discard, rc)
		rc.Close()
	}
	if _, rc, err := env.files.Download(ctx, b.ID, video.Id); err != nil {
		t.Fatalf("Download(recipient) = %v", err)
	} else {
		io.Copy(io.Discard, rc)
		rc.Close()
	}
}

// TestVideoPosterFrameAccess covers the second, easier-to-miss half of the
// migration: a poster frame is reached through its parent message, and the
// thumbnail clause only matched `media` content until 0018 widened it. A video
// bubble that renders a poster would show a permanent broken image for the
// recipient without this.
func TestVideoPosterFrameAccess(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	video := uploadVideo(t, env, a.ID, "clip.webm")

	payload := bytes.Repeat([]byte{0xff, 0xd8, 0xff}, 256)
	poster, err := env.files.Upload(ctx, a.ID, files.UploadInput{
		Name: "poster.jpg", MIME: "image/jpeg", Size: int64(len(payload)),
		Body: bytes.NewReader(payload), IsThumb: true,
	})
	if err != nil {
		t.Fatalf("Upload poster: %v", err)
	}
	if _, err := env.files.LinkThumbnail(ctx, a.ID, video.Id, poster.Id); err != nil {
		t.Fatalf("LinkThumbnail: %v", err)
	}
	if _, _, err := env.messages.Send(ctx, a.ID, videoReq(chatID, uuid.NewString(), video.Id, 900)); err != nil {
		t.Fatalf("Send video: %v", err)
	}

	// The parent now carries the poster id, so the bubble can render it.
	resolved, err := env.files.Resolve(ctx, a.ID, video.Id)
	if err != nil || resolved.GetThumbnailFileId() != poster.Id {
		t.Fatalf("Resolve thumbnail_file_id = %q (%v), want %s", resolved.GetThumbnailFileId(), err, poster.Id)
	}
	// Outsider refused, recipient allowed — the thumbnail path is a real access
	// gate, not a shortcut around the membership check.
	if _, _, err := env.files.Download(ctx, c.ID, poster.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download poster(outsider) = %v, want ErrForbidden", err)
	}
	if _, rc, err := env.files.Download(ctx, b.ID, poster.Id); err != nil {
		t.Fatalf("Download poster(recipient) = %v", err)
	} else {
		got, rerr := io.ReadAll(rc)
		rc.Close()
		if rerr != nil || !bytes.Equal(got, payload) {
			t.Fatalf("poster bytes mismatch (err=%v)", rerr)
		}
	}
}

// TestVideoValidation pins the server-side cap. A client-side cap alone would
// be advisory: the 60s limit has to be refused here to mean anything.
func TestVideoValidation(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	video := uploadVideo(t, env, a.ID, "clip.webm")

	cases := []struct {
		name       string
		durationMs uint32
		wantErr    bool
	}{
		// Zero is refused: there is no such thing as an instant clip, and
		// accepting it would let a client store a row whose length is unknown.
		{"zero duration", 0, true},
		// The cap is inclusive, and it has to be. The client auto-stops its
		// timer at exactly 60s, so a clip that lands on the boundary reports
		// 60000 and must be accepted.
		{"one second under the cap", 59_999, false},
		{"exactly at the cap", 60_000, false},
		{"one millisecond over the cap", 60_001, true},
		{"absurd", 15 * 60 * 1000, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := env.messages.Send(ctx, a.ID, videoReq(chatID, uuid.NewString(), video.Id, tc.durationMs))
			if tc.wantErr {
				if !errors.Is(err, messages.ErrInvalid) {
					t.Fatalf("Send(duration=%d) = %v, want ErrInvalid", tc.durationMs, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Send(duration=%d) = %v, want accepted", tc.durationMs, err)
			}
		})
	}

	// A blank file id cannot be resolved, so it surfaces as ErrNotFound rather
	// than ErrInvalid — the same contract voice, sticker and media already have,
	// because content is resolved before it is validated.
	if _, _, err := env.messages.Send(ctx, a.ID, videoReq(chatID, uuid.NewString(), "", 1000)); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Send(no file id) = %v, want ErrNotFound", err)
	}
	// A file the sender does not own is likewise unresolvable.
	if _, _, err := env.messages.Send(ctx, b.ID, videoReq(chatID, uuid.NewString(), video.Id, 1000)); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Send(foreign file) = %v, want ErrNotFound", err)
	}
}

// TestVideoSearchByFileName covers Workstream C. Before migration 0018 a
// video was unsearchable by name because search_tsv only projected text,
// captions and poll questions — the `video` kind filter could never match.
func TestVideoSearchByFileName(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	video := uploadVideo(t, env, a.ID, "harbour-cam.webm")
	msg, _, err := env.messages.Send(ctx, a.ID, videoReq(chatID, uuid.NewString(), video.Id, 3000))
	if err != nil {
		t.Fatalf("Send video: %v", err)
	}

	// beforeSeq is an exclusive upper bound; 999 stands in for "no bound", the
	// same sentinel the search suite uses.
	hits, _, err := env.messages.Search(ctx, chatID, "harbour", 999, 50, b.ID)
	if err != nil {
		t.Fatalf("Search by file name: %v", err)
	}
	if len(hits) != 1 || hits[0].Id != msg.Id {
		t.Fatalf("per-chat hits = %d (%+v), want exactly the video", len(hits), hits)
	}

	// The global path with the video kind filter, which 0018's widened index is
	// what makes non-empty.
	global, err := env.messages.GlobalSearch(ctx, "harbour", "video", 0, "", 50, b.ID)
	if err != nil {
		t.Fatalf("GlobalSearch: %v", err)
	}
	if len(global) != 1 || global[0].Id != msg.Id {
		t.Fatalf("global hits = %d (%+v), want exactly the video", len(global), global)
	}
	// A different kind filter must not match it.
	if other, err := env.messages.GlobalSearch(ctx, "harbour", "text", 0, "", 50, b.ID); err != nil {
		t.Fatalf("GlobalSearch(kind=text): %v", err)
	} else if len(other) != 0 {
		t.Fatalf("kind=text hits = %d, want 0", len(other))
	}
	// An outsider's conversation is not searchable by the participant.
	if leaked, err := env.messages.GlobalSearch(ctx, "harbour", "video", 0, "", 50, env.newUser(t).ID); err != nil {
		t.Fatalf("GlobalSearch(outsider): %v", err)
	} else if len(leaked) != 0 {
		t.Fatalf("outsider saw %d hits, want 0", len(leaked))
	}
}

// TestGlobalVideoSearchByFileName pins the same filename lookup through the
// global endpoint the Cmd/Ctrl+K palette calls, across a conversation the
// searcher belongs to. Without it, per-chat search could pass while the palette
// silently returned nothing.
func TestGlobalVideoSearchByFileName(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)

	file := uploadVideo(t, env, a.ID, "clip.mp4")
	if _, _, err := env.messages.Send(ctx, a.ID, &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: uuid.NewString(),
		Content: &rpc.MessageContent{Type: &rpc.MessageContent_Video{Video: &rpc.VideoContent{
			File:       file,
			DurationMs: 2500,
		}}},
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	// "clip" is the token the index derives from clip.mp4, so a user typing the
	// stem of the filename finds it.
	hits, err := env.messages.GlobalSearch(ctx, "clip", "", 0, "", 50, b.ID)
	if err != nil {
		t.Fatalf("GlobalSearch: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("global hits = %d (%v), want 1", len(hits), hits)
	}
	if hits[0].GetContent().GetVideo() == nil {
		t.Fatalf("global hit is not a video: %+v", hits[0].GetContent())
	}
	if hits[0].GetConversationId() != chatID {
		t.Fatalf("hit conversation = %s, want %s", hits[0].GetConversationId(), chatID)
	}

	// The kind filter has to accept "video", or the palette's filter chip would
	// reject the only kind this feature adds.
	onlyVideo, err := env.messages.GlobalSearch(ctx, "clip", "video", 0, "", 50, b.ID)
	if err != nil {
		t.Fatalf("GlobalSearch(kind=video): %v", err)
	}
	if len(onlyVideo) != 1 {
		t.Fatalf("kind=video hits = %d, want 1", len(onlyVideo))
	}
	if only, err := env.messages.GlobalSearch(ctx, "clip", "text", 0, "", 50, b.ID); err != nil {
		t.Fatalf("GlobalSearch(kind=text): %v", err)
	} else if len(only) != 0 {
		t.Fatalf("kind=text hits = %d, want 0", len(only))
	}

	// A non-member must not see the hit at all.
	if outsider, err := env.messages.GlobalSearch(ctx, "clip", "", 0, "", 50, c.ID); err != nil {
		t.Fatalf("GlobalSearch(outsider): %v", err)
	} else if len(outsider) != 0 {
		t.Fatalf("outsider sees %d hits, want 0", len(outsider))
	}
}
