//go:build e2e

package e2e

import (
	"bytes"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
)

// TestRoundVideoWireJourney drives a recorded clip end to end: upload as
// kind=video, send as a video message, and check that the recipient sees the
// authoritative kind, the duration and the resolved file metadata — and that
// file_accessible gates the bytes by membership, which is the half of
// migration 0018 that only a real download can prove.
func TestRoundVideoWireJourney(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "vid-alice-"+uuid.NewString()[:8]+"@bloom.test", "vid-alice")
	bob := s.signUp(t, "vid-bob-"+uuid.NewString()[:8]+"@bloom.test", "vid-bob")
	carol := s.signUp(t, "vid-carol-"+uuid.NewString()[:8]+"@bloom.test", "vid-carol")
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	if a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil ||
		b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil {
		t.Fatal("timed out waiting for Hello")
	}

	// Prime the fresh chat channel so the video's seq is deterministic.
	sendText(a, "vid-prime", chatID, "prime")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("prime ack missing")
	}

	// Upload the clip and a poster frame. The clip is kind=video; the poster is
	// a thumb linked against it, which is what a collapsed bubble renders.
	//
	// The payload starts with the real EBML magic (1a 45 df a3). It is not a
	// decodable movie, but the server sniffs the leading bytes with
	// http.DetectContentType on this path, and that magic is what makes it
	// resolve to video/webm — so a fixture that skipped it would be stored as
	// application/octet-stream and prove nothing about the mime the client
	// actually sends.
	clip := s.uploadForm(t, alice.AccessToken, "clip.webm", "video/webm", "video",
		append([]byte{0x1a, 0x45, 0xdf, 0xa3}, bytes.Repeat([]byte{0x00, 0x9f, 0x42}, 128)...))
	if clip["kind"] != "MEDIA_KIND_VIDEO" {
		t.Fatalf("clip kind = %v, want MEDIA_KIND_VIDEO", clip["kind"])
	}
	clipID := clip["id"].(string)
	poster := s.uploadForm(t, alice.AccessToken, "poster.png", "image/png", "thumb", tinyPNG(t))
	posterID := poster["id"].(string)
	// A poster frame is linked through the same PATCH endpoint photos use, so
	// this also pins that the parent-kind guard accepts a video parent.
	res := s.request(t, "PATCH", "/v1/files/"+clipID+"/thumbnail", alice.AccessToken, map[string]string{
		"thumbnail_file_id": posterID,
	})
	var linked struct {
		File map[string]any `json:"file"`
	}
	decodeJSON(t, res, &linked)
	if linked.File["thumbnailFileId"] != posterID {
		t.Fatalf("linked thumbnailFileId = %v, want %s", linked.File["thumbnailFileId"], posterID)
	}

	a.send(&rpc.ClientEnvelope{RequestId: "vid-send", Msg: &rpc.ClientEnvelope_SendMessage{
		SendMessage: &rpc.SendMessage{
			ConversationId:  chatID,
			ClientMessageId: uuid.NewString(),
			Content: &rpc.MessageContent{
				Type: &rpc.MessageContent_Video{Video: &rpc.VideoContent{
					File:       &rpc.File{Id: clipID},
					DurationMs: 7400,
				}},
			},
		},
	}})
	ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if ack == nil || ack.GetAck().GetSeq() != 2 {
		t.Fatalf("video send ack = %+v", ack.GetAck())
	}
	echo := b.receive(func(env *rpc.ServerEnvelope) bool {
		msgs := env.GetNewMessages().GetMessages()
		return len(msgs) > 0 && msgs[0].GetSeq() == 2
	}, envelopeTimeout)
	if echo == nil {
		t.Fatal("timed out waiting for bob's video echo")
	}
	video := echo.GetNewMessages().GetMessages()[0]
	// Without a kindFromRow mapping this would arrive as MESSAGE_KIND_TEXT and
	// the client would try to render the clip as a text bubble.
	if video.GetKind() != rpc.MessageKind_MESSAGE_KIND_VIDEO {
		t.Fatalf("bob got kind %s, want MESSAGE_KIND_VIDEO", video.GetKind())
	}
	vc := video.GetContent().GetVideo()
	if vc.GetFile().GetId() != clipID || vc.GetDurationMs() != 7400 {
		t.Fatalf("video content mismatch: %+v", vc)
	}
	// The server resolves the file, so the recipient also receives the mime and
	// the poster id it needs to render without a second request.
	if vc.GetFile().GetMime() != "video/webm" {
		t.Fatalf("resolved mime = %q, want video/webm", vc.GetFile().GetMime())
	}
	if vc.GetFile().GetThumbnailFileId() != posterID {
		t.Fatalf("thumbnail_file_id = %q, want %s", vc.GetFile().GetThumbnailFileId(), posterID)
	}

	// Download gating for both payloads: the participant streams them, the
	// outsider is refused. The poster is reached through its parent message, so
	// it exercises the thumbnail clause of file_accessible.
	for _, tc := range []struct {
		name string
		id   string
	}{
		{"clip", clipID},
		{"poster", posterID},
	} {
		if status, _ := s.downloadBytes(t, bob.AccessToken, tc.id); status != 200 {
			t.Fatalf("participant download %s status = %d, want 200", tc.name, status)
		}
		if status, _ := s.downloadBytes(t, carol.AccessToken, tc.id); status != 403 {
			t.Fatalf("outsider download %s status = %d, want 403", tc.name, status)
		}
	}

	// A clip past the server cap is refused as invalid content, on the wire, so
	// the client's "sending" state resolves instead of hanging.
	a.send(&rpc.ClientEnvelope{RequestId: "vid-too-long", Msg: &rpc.ClientEnvelope_SendMessage{
		SendMessage: &rpc.SendMessage{
			ConversationId:  chatID,
			ClientMessageId: uuid.NewString(),
			Content: &rpc.MessageContent{
				Type: &rpc.MessageContent_Video{Video: &rpc.VideoContent{
					File:       &rpc.File{Id: clipID},
					DurationMs: 60_001,
				}},
			},
		},
	}})
	if errEv := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetError() != nil }, envelopeTimeout); errEv == nil {
		t.Fatal("expected an error frame for an over-length video")
	} else if errEv.GetError().GetCode() != rpc.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("over-length error = %+v, want INVALID", errEv.GetError())
	}
	// And the refused message left no row behind, so the next seq is unchanged.
	sendText(a, "vid-after", chatID, "after")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("post-rejection ack missing")
	} else if ack.GetAck().GetSeq() != 3 {
		t.Fatalf("seq after a rejected send = %d, want 3", ack.GetAck().GetSeq())
	}
}
