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

// gifReq builds a GIF send request. As with video, the client only names the
// file: the server re-resolves the authoritative metadata, so nothing else in
// the payload can be trusted.
func gifReq(chatID, clientID, fileID string) *rpc.SendMessage {
	return &rpc.SendMessage{
		ConversationId:  chatID,
		ClientMessageId: clientID,
		Content: &rpc.MessageContent{
			Type: &rpc.MessageContent_Gif{Gif: &rpc.GifContent{File: &rpc.File{Id: fileID}}},
		},
	}
}

// uploadGif registers an animated-image file owned by owner.
func uploadGif(t *testing.T, env *testEnv, ownerID, name string) *rpc.File {
	t.Helper()
	payload := bytes.Repeat([]byte("GIF89a"), 128)
	up, err := env.files.Upload(ctx, ownerID, files.UploadInput{
		Name: name, MIME: "image/gif", Kind: rpc.MediaKind_MEDIA_KIND_VIDEO,
		Size: int64(len(payload)), Body: bytes.NewReader(payload),
	})
	if err != nil {
		t.Fatalf("Upload gif: %v", err)
	}
	return up
}

func uploadThumb(t *testing.T, env *testEnv, ownerID, name string) (*rpc.File, []byte) {
	t.Helper()
	payload := bytes.Repeat([]byte{0xff, 0xd8, 0xff}, 256)
	up, err := env.files.Upload(ctx, ownerID, files.UploadInput{
		Name: name, MIME: "image/jpeg", Size: int64(len(payload)),
		Body: bytes.NewReader(payload), IsThumb: true,
	})
	if err != nil {
		t.Fatalf("Upload thumb: %v", err)
	}
	return up, payload
}

// TestGifSendAndDelivery is the proof that 0021 taught file_accessible the gif
// shape. Without that clause nothing here fails loudly: the GIF uploads, the
// message sends, the sender sees it, and every *recipient* gets a broken image
// forever. That is the failure mode a new content arm has by default.
func TestGifSendAndDelivery(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	gif := uploadGif(t, env, a.ID, "celebrate.gif")

	if _, _, err := env.messages.Send(ctx, a.ID, gifReq(chatID, uuid.NewString(), gif.Id)); err != nil {
		t.Fatalf("Send gif: %v", err)
	}

	// The recipient can read it. This is the assertion the migration exists for.
	if _, rc, err := env.files.Download(ctx, b.ID, gif.Id); err != nil {
		t.Fatalf("Download gif(recipient) = %v; 0021 did not teach file_accessible the gif shape", err)
	} else {
		rc.Close()
	}
	// An outsider cannot: the new shape must not have become a hole in the
	// membership gate.
	if _, _, err := env.files.Download(ctx, c.ID, gif.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download gif(outsider) = %v, want ErrForbidden", err)
	}
}

// TestGifPosterIsReachableFromTheMessage covers the still frame. It is not named
// by the message: it rides on File.thumbnail_file_id, linked with the same
// LinkThumbnail call video uses, so the existing parent check in file_accessible
// is what makes it reachable. Without that a GIF renders as a blank bubble until
// the animation decodes, for every member, with no error logged.
func TestGifPosterIsReachableFromTheMessage(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	gif := uploadGif(t, env, a.ID, "wave.gif")
	poster, payload := uploadThumb(t, env, a.ID, "wave-poster.jpg")
	if _, err := env.files.LinkThumbnail(ctx, a.ID, gif.Id, poster.Id); err != nil {
		t.Fatalf("LinkThumbnail: %v", err)
	}
	if _, _, err := env.messages.Send(ctx, a.ID, gifReq(chatID, uuid.NewString(), gif.Id)); err != nil {
		t.Fatalf("Send gif with poster: %v", err)
	}

	// The parent now carries the still, so the bubble can render it before decode.
	resolved, err := env.files.Resolve(ctx, a.ID, gif.Id)
	if err != nil || resolved.GetThumbnailFileId() != poster.Id {
		t.Fatalf("Resolve thumbnail_file_id = %q (%v), want %s", resolved.GetThumbnailFileId(), err, poster.Id)
	}
	// Outsider refused, recipient allowed.
	if _, _, err := env.files.Download(ctx, c.ID, poster.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download poster(outsider) = %v, want ErrForbidden", err)
	}
	if _, rc, err := env.files.Download(ctx, b.ID, poster.Id); err != nil {
		t.Fatalf("Download poster(recipient) = %v; the gif.file parent clause is not reaching the still", err)
	} else {
		got, rerr := io.ReadAll(rc)
		rc.Close()
		if rerr != nil || !bytes.Equal(got, payload) {
			t.Fatalf("poster bytes mismatch (err=%v)", rerr)
		}
	}
}

// TestGifCannotBeBorrowed is the security half: the animated file is resolved
// through the files service, so a sender cannot post someone else's GIF by
// naming it. Without this the gif.file clause in file_accessible would be
// granting chat members access to a file the sender had no claim on.
func TestGifCannotBeBorrowed(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	cGif := uploadGif(t, env, c.ID, "c-private.gif")
	aGif := uploadGif(t, env, a.ID, "mine.gif")

	if _, _, err := env.messages.Send(ctx, a.ID, gifReq(chatID, uuid.NewString(), cGif.Id)); !errors.Is(err, messages.ErrNotFound) {
		t.Fatalf("Send naming another user's gif = %v, want ErrNotFound", err)
	}
	// And a real GIF of one's own still goes through, so the check above is a
	// refusal rather than the arm being broken outright.
	if _, _, err := env.messages.Send(ctx, a.ID, gifReq(chatID, uuid.NewString(), aGif.Id)); err != nil {
		t.Fatalf("Send own gif: %v", err)
	}
}

// TestGifThumbnailIsReachable covers the third new clause: a GIF's own generated
// thumbnail, reachable by the same rule as every other attachment's.
func TestGifThumbnailIsReachable(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b, c := env.newUser(t), env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	gif := uploadGif(t, env, a.ID, "thumbed.gif")
	thumb, _ := uploadThumb(t, env, a.ID, "thumbed-thumb.jpg")
	if _, err := env.files.LinkThumbnail(ctx, a.ID, gif.Id, thumb.Id); err != nil {
		t.Fatalf("LinkThumbnail: %v", err)
	}
	if _, _, err := env.messages.Send(ctx, a.ID, gifReq(chatID, uuid.NewString(), gif.Id)); err != nil {
		t.Fatalf("Send gif: %v", err)
	}
	if _, rc, err := env.files.Download(ctx, b.ID, thumb.Id); err != nil {
		t.Fatalf("Download gif thumb(recipient) = %v", err)
	} else {
		rc.Close()
	}
	if _, _, err := env.files.Download(ctx, c.ID, thumb.Id); !errors.Is(err, files.ErrForbidden) {
		t.Fatalf("Download gif thumb(outsider) = %v, want ErrForbidden", err)
	}
}

// TestGifKindIsReported pins the enum plumbing end to end: a stored GIF must come
// back as MESSAGE_KIND_GIF, not as the TEXT default an unrecognized kind falls
// through to.
func TestGifKindIsReported(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	gif := uploadGif(t, env, a.ID, "kindy.gif")
	if _, _, err := env.messages.Send(ctx, a.ID, gifReq(chatID, uuid.NewString(), gif.Id)); err != nil {
		t.Fatalf("Send gif: %v", err)
	}
	// List takes the observer so it can fill in "read by me"; b is a member and
	// can see the chat at all.
	// beforeSeq is an exclusive upper bound, so 0 would return nothing; 999 is
	// the "no bound" sentinel the search suite uses.
	msgs, _, err := env.messages.List(ctx, chatID, 999, 50, b.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, m := range msgs {
		if m.GetContent().GetGif() == nil {
			continue
		}
		if m.GetKind() != rpc.MessageKind_MESSAGE_KIND_GIF {
			t.Fatalf("kind = %v, want MESSAGE_KIND_GIF; an unmapped row kind is served as TEXT and the animation never animates", m.GetKind())
		}
		return
	}
	t.Fatal("the GIF did not come back at all")
}

// TestGifIsSearchableByName mirrors 0018's argument for video: a GIF sent with no
// caption would otherwise be unsearchable by name, and the `gif` kind filter
// added to search_tsv would return nothing forever.
func TestGifIsSearchableByName(t *testing.T) {
	env := infra(t)
	env.requireFiles(t)

	a, b := env.newUser(t), env.newUser(t)
	chatID := env.newDirect(t, a, b)
	gif := uploadGif(t, env, a.ID, "harbour-lanterns.gif")
	msg, _, err := env.messages.Send(ctx, a.ID, gifReq(chatID, uuid.NewString(), gif.Id))
	if err != nil {
		t.Fatalf("Send gif: %v", err)
	}

	// beforeSeq is an exclusive upper bound; 999 stands in for "no bound".
	hits, _, err := env.messages.Search(ctx, chatID, "harbour", 999, 50, b.ID)
	if err != nil {
		t.Fatalf("Search by file name: %v", err)
	}
	if len(hits) != 1 || hits[0].Id != msg.Id {
		t.Fatalf("per-chat hits = %d (%+v), want exactly the gif", len(hits), hits)
	}

	global, err := env.messages.GlobalSearch(ctx, "harbour", "gif", 0, "", 50, b.ID)
	if err != nil {
		t.Fatalf("GlobalSearch: %v", err)
	}
	if len(global) != 1 || global[0].Id != msg.Id {
		t.Fatalf("global hits = %d (%+v), want exactly the gif", len(global), global)
	}
	// A different kind filter must not match it.
	if other, err := env.messages.GlobalSearch(ctx, "harbour", "text", 0, "", 50, b.ID); err != nil {
		t.Fatalf("GlobalSearch(kind=text): %v", err)
	} else if len(other) != 0 {
		t.Fatalf("kind=text hits = %d, want 0", len(other))
	}
	// A non-member must not see it through the global endpoint.
	if leaked, err := env.messages.GlobalSearch(ctx, "harbour", "gif", 0, "", 50, env.newUser(t).ID); err != nil {
		t.Fatalf("GlobalSearch(outsider): %v", err)
	} else if len(leaked) != 0 {
		t.Fatalf("outsider saw %d hits, want 0", len(leaked))
	}
}
