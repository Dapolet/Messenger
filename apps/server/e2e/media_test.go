//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/rpc"
)

// uploadForm posts a multipart file body to /v1/files and returns the parsed
// {"file": {...}} object.
func (s *stack) uploadForm(t *testing.T, token, fileName, mime, kind string, payload []byte) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if kind != "" {
		if err := w.WriteField("kind", kind); err != nil {
			t.Fatalf("write kind field: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}

	req, err := http.NewRequest("POST", s.srv.URL+"/v1/files", &buf)
	if err != nil {
		t.Fatalf("new upload request: %v", err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("X-Forwarded-For", clientAddr)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/files: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/files status = %d: %s", res.StatusCode, body)
	}
	var out struct {
		File map[string]any `json:"file"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode upload response %q: %v", body, err)
	}
	return out.File
}

// sendMedia queues a media message over the websocket.
func sendMedia(c *wsClient, reqID, chatID, fileID, caption string) {
	c.send(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_SendMessage{
			SendMessage: &rpc.SendMessage{
				ConversationId:  chatID,
				ClientMessageId: uuid.NewString(),
				Content: &rpc.MessageContent{
					Type: &rpc.MessageContent_Media{
						Media: &rpc.MediaContent{File: &rpc.File{Id: fileID}, Caption: caption},
					},
				},
			},
		},
	})
}

func mediaEdit(chatID, messageID string, content *rpc.MessageContent) *rpc.EditMessage {
	return &rpc.EditMessage{ConversationId: chatID, MessageId: messageID, Content: content}
}

func mediaContent(fileID, caption string) *rpc.MessageContent {
	return &rpc.MessageContent{Type: &rpc.MessageContent_Media{Media: &rpc.MediaContent{File: &rpc.File{Id: fileID}, Caption: caption}}}
}

func (s *stack) downloadBytes(t *testing.T, token, id string) (int, []byte) {
	t.Helper()
	res := s.request(t, "GET", "/v1/files/"+id, token, nil)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read download body: %v", err)
	}
	return res.StatusCode, body
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	if err := png.Encode(buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

// TestMediaMessageJourney exercises the full media loop: REST upload, WS media
// message, faithful fanout with authoritative metadata, authed download for
// owner and participant (and refusal for an outsider), and caption-only edits.
func TestMediaMessageJourney(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "alice-media-"+uuid.NewString()[:8]+"@morse.test", "alice-media")
	bob := s.signUp(t, "bob-media-"+uuid.NewString()[:8]+"@morse.test", "bob-media")
	carol := s.signUp(t, "carol-media-"+uuid.NewString()[:8]+"@morse.test", "carol-media")

	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	if a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil ||
		b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil {
		t.Fatal("timed out waiting for Hello")
	}

	// Upload with no kind field: the server derives photo from the header.
	payload := tinyPNG(t)
	sum := sha256.Sum256(payload)
	file := s.uploadForm(t, alice.AccessToken, "tiny.png", "image/png", "", payload)
	if id, _ := file["id"].(string); id == "" {
		t.Fatalf("upload missing id: %+v", file)
	}
	if file["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("upload sha256 = %v, want the client-side digest", file["sha256"])
	}
	if file["kind"] != "MEDIA_KIND_PHOTO" {
		t.Fatalf("upload kind = %v, want MEDIA_KIND_PHOTO", file["kind"])
	}
	if size, ok := file["size"].(string); !ok || size != strconv.Itoa(len(payload)) {
		t.Fatalf("upload size = %v, want %d", file["size"], len(payload))
	}
	if width, ok := file["width"].(float64); !ok || width != 1 {
		t.Fatalf("upload width = %v, want 1", file["width"])
	}
	fileID := file["id"].(string)

	// The very first publish on a fresh chat channel always races the
	// receiver's subscription (see TestFullMessagingJourney), so prime the
	// channel with a text message before asserting the media fanout.
	sendText(a, "r-prime", chatID, "prime")
	primeAck := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if primeAck == nil || primeAck.GetAck().GetSeq() != 1 {
		t.Fatalf("prime ack = %+v", primeAck.GetAck())
	}

	// Alice sends a media message; Bob receives it as MESSAGE_KIND_MEDIA and
	// the fanned-out File metadata is rebuilt from the DB (name, sha, dims).
	sendMedia(a, "r-media-1", chatID, fileID, "tiny photo")
	ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if ack == nil || ack.GetAck().GetSeq() != 2 || ack.GetAck().GetConversationId() != chatID {
		t.Fatalf("media send ack = %+v", ack.GetAck())
	}
	echo := b.receive(func(env *rpc.ServerEnvelope) bool {
		msgs := env.GetNewMessages().GetMessages()
		return len(msgs) > 0 && msgs[0].GetSeq() == 2
	}, envelopeTimeout)
	if echo == nil {
		t.Fatal("timed out waiting for bob's media echo")
	}
	got := echo.GetNewMessages().GetMessages()[0]
	if got.GetKind() != rpc.MessageKind_MESSAGE_KIND_MEDIA {
		t.Fatalf("bob got kind %s, want MESSAGE_KIND_MEDIA", got.GetKind())
	}
	wire := got.GetContent().GetMedia().GetFile()
	if wire.GetId() != fileID || got.GetContent().GetMedia().GetCaption() != "tiny photo" {
		t.Fatalf("bob media content mismatch: %+v", got.GetContent())
	}
	if wire.GetName() != "tiny.png" || wire.GetMime() != "image/png" || wire.GetSha256() != hex.EncodeToString(sum[:]) {
		t.Fatalf("authoritative file metadata missing: %+v", wire)
	}
	if wire.Width == nil || *wire.Width != 1 || wire.Height == nil || *wire.Height != 1 {
		t.Fatalf("authoritative dims missing: %+v", wire)
	}

	// Download authz: owner and participant stream exact bytes; outsider 403;
	// unknown id 404.
	for _, tok := range []string{alice.AccessToken, bob.AccessToken} {
		status, body := s.downloadBytes(t, tok, fileID)
		if status != http.StatusOK || !bytes.Equal(body, payload) {
			t.Fatalf("authorized download status = %d, bytes match = %v", status, bytes.Equal(body, payload))
		}
	}
	if status, _ := s.downloadBytes(t, carol.AccessToken, fileID); status != http.StatusForbidden {
		t.Fatalf("outsider download status = %d, want 403", status)
	}
	if status, _ := s.downloadBytes(t, alice.AccessToken, uuid.NewString()); status != http.StatusNotFound {
		t.Fatalf("unknown file download status = %d, want 404", status)
	}
	// Unauthenticated uploads are refused.
	if status, _ := s.downloadBytes(t, "", fileID); status != http.StatusUnauthorized {
		t.Fatalf("anonymous download status = %d, want 401", status)
	}

	// Caption-only edit propagates; switching the file id errors.
	messageID := ack.GetAck().GetMessageId()
	a.send(&rpc.ClientEnvelope{RequestId: "r-media-edit", Msg: &rpc.ClientEnvelope_EditMessage{EditMessage: mediaEdit(chatID, messageID, mediaContent(fileID, "edited"))}})
	updated := b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetMessageUpdated() != nil }, envelopeTimeout)
	if updated == nil || updated.GetMessageUpdated().GetMessage().GetContent().GetMedia().GetFile().GetId() != fileID ||
		updated.GetMessageUpdated().GetMessage().GetContent().GetMedia().GetCaption() != "edited" {
		t.Fatalf("caption edit not propagated: %+v", updated.GetMessageUpdated())
	}
	a.send(&rpc.ClientEnvelope{RequestId: "r-media-bad-edit", Msg: &rpc.ClientEnvelope_EditMessage{EditMessage: mediaEdit(chatID, messageID, mediaContent(uuid.NewString(), "x"))}})
	if err := a.expectError(envelopeTimeout); err == nil {
		t.Fatal("expected an error for switching the media file id on edit")
	}
}
