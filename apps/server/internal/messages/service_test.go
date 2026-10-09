package messages

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"bloom/server/internal/rpc"
)

func textContent(text string) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: text}},
	}
}

func mediaContent(file *rpc.File, caption string) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Media{Media: &rpc.MediaContent{File: file, Caption: caption}},
	}
}

func textWithEntities(text string, entities []*rpc.TextEntity) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Text{Text: &rpc.TextContent{Text: text, Entities: entities}},
	}
}

func ent(kind rpc.EntityType, offset, length uint32) *rpc.TextEntity {
	return &rpc.TextEntity{Type: kind, Offset: offset, Length: length}
}

func voiceContent(file *rpc.File, durationMS uint32) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Voice{Voice: &rpc.VoiceContent{File: file, DurationMs: durationMS}},
	}
}

func stickerContent(file *rpc.File, emoji string) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Sticker{Sticker: &rpc.StickerContent{File: file, Emoji: emoji}},
	}
}

func locationContent(lat, lng float64, name string) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Location{Location: &rpc.LocationContent{Latitude: lat, Longitude: lng, Name: name}},
	}
}

func contactContent(userID string) *rpc.MessageContent {
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Contact{Contact: &rpc.ContactContent{UserId: userID}},
	}
}

func pollContent(question string, anonymous bool, optionTexts ...string) *rpc.MessageContent {
	opts := make([]*rpc.PollOption, 0, len(optionTexts))
	for i, text := range optionTexts {
		opts = append(opts, &rpc.PollOption{Text: text, Id: uint32(i + 1)})
	}
	return &rpc.MessageContent{
		Type: &rpc.MessageContent_Poll{Poll: &rpc.PollContent{Poll: &rpc.Poll{Question: question, Options: opts, Anonymous: anonymous}}},
	}
}

func fileID(kind rpc.MediaKind) *rpc.File {
	return &rpc.File{Id: "11111111-2222-3333-4444-555555555555", Kind: kind, Name: "x", Mime: "image/png", Size: 5}
}

func TestMarshalContentTextEntities(t *testing.T) {
	// In-bounds entities are accepted and preserved through the jsonb form.
	content := textWithEntities("hello @bob", []*rpc.TextEntity{
		ent(rpc.EntityType_ENTITY_TYPE_MENTION, 6, 4),
		ent(rpc.EntityType_ENTITY_TYPE_BOLD, 0, 5),
	})
	b, _, err := marshalContent(content)
	if err != nil {
		t.Fatalf("valid entities: err = %v", err)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := out.GetText().GetEntities(); len(got) != 2 || got[0].GetType() != rpc.EntityType_ENTITY_TYPE_MENTION {
		t.Fatalf("entities not preserved: %+v", got)
	}

	// Plain text without entities stays accepted (legacy payloads).
	if _, _, err := marshalContent(textContent("hi")); err != nil {
		t.Fatalf("no entities: err = %v", err)
	}

	// Span past the end of the text is rejected.
	if _, _, err := marshalContent(textWithEntities("hi", []*rpc.TextEntity{ent(rpc.EntityType_ENTITY_TYPE_BOLD, 0, 3)})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("overflow entity: err = %v, want ErrInvalid", err)
	}
	// Zero-length spans are rejected.
	if _, _, err := marshalContent(textWithEntities("hi", []*rpc.TextEntity{ent(rpc.EntityType_ENTITY_TYPE_URL, 1, 0)})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero-length entity: err = %v, want ErrInvalid", err)
	}
	// Offset past the end is rejected.
	if _, _, err := marshalContent(textWithEntities("hi", []*rpc.TextEntity{ent(rpc.EntityType_ENTITY_TYPE_BOLD, 2, 1)})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("offset past end: err = %v, want ErrInvalid", err)
	}
	// Unknown entity types are rejected.
	if _, _, err := marshalContent(textWithEntities("hi", []*rpc.TextEntity{ent(rpc.EntityType(99), 0, 2)})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown type: err = %v, want ErrInvalid", err)
	}
}

func TestMarshalContentURLEntitySchemes(t *testing.T) {
	// A URL entity renders as an anchor in the client, so only http(s) spans
	// may be stored (see safeURLEntity). Every other scheme — and a span that
	// does not parse as an absolute URL at all — must be refused so a message
	// can never carry a clickable script or file.
	urlEntity := func(url, text string) *rpc.MessageContent {
		offset := strings.Index(text, url)
		return textWithEntities(text, []*rpc.TextEntity{ent(rpc.EntityType_ENTITY_TYPE_URL, uint32(offset), uint32(len(url)))})
	}

	for _, url := range []string{
		"https://bloom.dev/x?q=1",
		"https://example.com/a%20b",
		"http://192.168.0.2:9000/obj",
		"HTTP://EXAMPLE.com/Uppercase",
	} {
		if _, _, err := marshalContent(urlEntity(url, "see "+url+" now")); err != nil {
			t.Errorf("url %q: err = %v, want accepted", url, err)
		}
	}

	for _, url := range []string{
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/hosts",
		"ftp://example.com/file",
		"about:blank",
		"example.com/no-scheme",
	} {
		if _, _, err := marshalContent(urlEntity(url, "go "+url)); !errors.Is(err, ErrInvalid) {
			t.Errorf("url %q: err = %v, want ErrInvalid", url, err)
		}
	}

	// A whole-text entity equal to a plain http(s) URL with no surrounding
	// prose is the common compose shape and stays accepted.
	if _, _, err := marshalContent(urlEntity("https://bloom.dev", "https://bloom.dev")); err != nil {
		t.Errorf("bare url: err = %v, want accepted", err)
	}
}

func TestMarshalContentText(t *testing.T) {
	if _, _, err := marshalContent(nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil content: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(&rpc.MessageContent{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty oneof: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(textContent("")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty text: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(textContent(strings.Repeat("x", maxTextLen+1))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize text: err = %v, want ErrInvalid", err)
	}

	b, kind, err := marshalContent(textContent("hello"))
	if err != nil {
		t.Fatalf("valid text: err = %v", err)
	}
	if kind != "text" {
		t.Fatalf("text kind = %q, want text", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("valid text: unmarshal back: %v", err)
	}
	if got := out.GetText().GetText(); got != "hello" {
		t.Fatalf("roundtrip text = %q, want %q", got, "hello")
	}

	// maxTextLen boundary is accepted.
	if _, _, err := marshalContent(textContent(strings.Repeat("y", maxTextLen))); err != nil {
		t.Fatalf("boundary text: err = %v", err)
	}
}

func TestMarshalContentMedia(t *testing.T) {
	fileID := "11111111-2222-3333-4444-555555555555"
	photo := func(k rpc.MediaKind) *rpc.File {
		return &rpc.File{Id: fileID, Kind: k, Name: "a.png", Mime: "image/png", Size: 5}
	}

	if _, _, err := marshalContent(mediaContent(nil, "")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing file: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(mediaContent(&rpc.File{}, "")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty file: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(mediaContent(photo(rpc.MediaKind_MEDIA_KIND_FILE), strings.Repeat("c", maxCaptionLen+1))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize caption: err = %v, want ErrInvalid", err)
	}

	b, kind, err := marshalContent(mediaContent(photo(rpc.MediaKind_MEDIA_KIND_PHOTO), "hi"))
	if err != nil {
		t.Fatalf("valid media: err = %v", err)
	}
	if kind != "media" {
		t.Fatalf("photo kind = %q, want media", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("valid media: unmarshal back: %v", err)
	}
	if got := out.GetMedia().GetCaption(); got != "hi" {
		t.Fatalf("roundtrip caption = %q, want %q", got, "hi")
	}
	if got := out.GetMedia().GetFile().GetId(); got != fileID {
		t.Fatalf("roundtrip file id = %q, want %q", got, fileID)
	}

	_, kind, err = marshalContent(mediaContent(photo(rpc.MediaKind_MEDIA_KIND_FILE), ""))
	if err != nil {
		t.Fatalf("file kind: err = %v", err)
	}
	if kind != "file" {
		t.Fatalf("file kind = %q, want file", kind)
	}
}

func TestMediaFileID(t *testing.T) {
	good := "11111111-2222-3333-4444-555555555555"
	if id, err := mediaFileID(&rpc.MediaContent{
		File: &rpc.File{Id: good, Kind: rpc.MediaKind_MEDIA_KIND_FILE},
	}); err != nil || id != good {
		t.Fatalf("good id: got (%q, %v), want (%q, nil)", id, err, good)
	}
	if _, err := mediaFileID(&rpc.MediaContent{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing media: err = %v, want ErrInvalid", err)
	}
	if _, err := mediaFileID(&rpc.MediaContent{File: &rpc.File{}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty id: err = %v, want ErrInvalid", err)
	}
	if _, err := mediaFileID(&rpc.MediaContent{File: &rpc.File{Id: "nope"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("non-uuid id: err = %v, want ErrInvalid", err)
	}
}

func TestKindFromRow(t *testing.T) {
	cases := map[string]rpc.MessageKind{
		"text":   rpc.MessageKind_MESSAGE_KIND_TEXT,
		"media":  rpc.MessageKind_MESSAGE_KIND_MEDIA,
		"file":   rpc.MessageKind_MESSAGE_KIND_FILE,
		"future": rpc.MessageKind_MESSAGE_KIND_TEXT,
	}
	for row, want := range cases {
		if got := kindFromRow(row); got != want {
			t.Errorf("kindFromRow(%q) = %v, want %v", row, got, want)
		}
	}
}

// fakeResolver resolves every file id to a fixed authoritative File.
type fakeResolver struct {
	files map[string]*rpc.File
}

func (f fakeResolver) Resolve(_ context.Context, _ string, fileID string) (*rpc.File, error) {
	if file, ok := f.files[fileID]; ok {
		return file, nil
	}
	return nil, ErrNotFound
}

func TestResolveContentMediaUsesAuthoritativeFile(t *testing.T) {
	fileID := "11111111-2222-3333-4444-555555555555"
	resolver := fakeResolver{files: map[string]*rpc.File{
		fileID: {Id: fileID, Kind: rpc.MediaKind_MEDIA_KIND_FILE, Name: "doc.pdf", Mime: "application/pdf", Size: 99, Sha256: "ab"},
	}}
	s := &Service{files: resolver}

	// Client-supplied metadata (e.g. bogus kind/mime) is replaced by the store's.
	clientContent := mediaContent(&rpc.File{
		Id:   fileID,
		Kind: rpc.MediaKind_MEDIA_KIND_PHOTO,
		Mime: "fabricated",
	}, "caption")

	b, kind, err := s.resolveContent(context.Background(), "owner", clientContent)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if kind != "file" {
		t.Fatalf("kind = %q, want file", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	f := out.GetMedia().GetFile()
	if f.GetName() != "doc.pdf" || f.GetMime() != "application/pdf" || f.GetSize() != 99 {
		t.Fatalf("authoritative metadata lost: %+v", f)
	}
	if out.GetMedia().GetCaption() != "caption" {
		t.Fatalf("caption lost: %q", out.GetMedia().GetCaption())
	}

	missing := fakeResolver{files: map[string]*rpc.File{}}
	s2 := &Service{files: missing}
	if _, _, err := s2.resolveContent(context.Background(), "owner", clientContent); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown file id: err = %v, want ErrNotFound", err)
	}
}

func TestMarshalContentVoice(t *testing.T) {
	valid := voiceContent(fileID(rpc.MediaKind_MEDIA_KIND_AUDIO), 1200)
	b, kind, err := marshalContent(valid)
	if err != nil {
		t.Fatalf("valid voice: %v", err)
	}
	if kind != "voice" {
		t.Fatalf("voice kind = %q, want voice", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip voice: %v", err)
	}
	if got := out.GetVoice().GetDurationMs(); got != 1200 {
		t.Fatalf("roundtrip duration = %d, want 1200", got)
	}

	if _, _, err := marshalContent(voiceContent(nil, 100)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing voice file: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(voiceContent(fileID(rpc.MediaKind_MEDIA_KIND_AUDIO), 0)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero duration: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(voiceContent(fileID(rpc.MediaKind_MEDIA_KIND_AUDIO), maxVoiceDurationMs+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize duration: err = %v, want ErrInvalid", err)
	}
}

func TestMarshalContentSticker(t *testing.T) {
	b, kind, err := marshalContent(stickerContent(fileID(rpc.MediaKind_MEDIA_KIND_PHOTO), "👍"))
	if err != nil {
		t.Fatalf("valid sticker: %v", err)
	}
	if kind != "sticker" {
		t.Fatalf("sticker kind = %q, want sticker", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip sticker: %v", err)
	}
	if got := out.GetSticker().GetEmoji(); got != "👍" {
		t.Fatalf("roundtrip emoji = %q, want 👍", got)
	}

	if _, _, err := marshalContent(stickerContent(nil, "x")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing sticker file: err = %v, want ErrInvalid", err)
	}
	// A 17-rune emoji string exceeds the 16-rune cap.
	if _, _, err := marshalContent(stickerContent(fileID(rpc.MediaKind_MEDIA_KIND_PHOTO), strings.Repeat("👍", 17))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize emoji: err = %v, want ErrInvalid", err)
	}
}

func TestMarshalContentLocation(t *testing.T) {
	b, kind, err := marshalContent(locationContent(51.5072, -0.1276, "London"))
	if err != nil {
		t.Fatalf("valid location: %v", err)
	}
	if kind != "location" {
		t.Fatalf("location kind = %q, want location", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip location: %v", err)
	}
	if got := out.GetLocation().GetLatitude(); got != 51.5072 {
		t.Fatalf("roundtrip lat = %v", got)
	}

	if _, _, err := marshalContent(locationContent(91, 0, "")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("lat out of range: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(locationContent(0, 181, "")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("lng out of range: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(locationContent(0, 0, strings.Repeat("n", maxLocationNameLen+1))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize name: err = %v, want ErrInvalid", err)
	}
}

func TestMarshalContentContact(t *testing.T) {
	uid := "11111111-2222-3333-4444-555555555555"
	b, kind, err := marshalContent(contactContent(uid))
	if err != nil {
		t.Fatalf("valid contact: %v", err)
	}
	if kind != "contact" {
		t.Fatalf("contact kind = %q, want contact", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip contact: %v", err)
	}
	if got := out.GetContact().GetUserId(); got != uid {
		t.Fatalf("roundtrip user_id = %q", got)
	}

	if _, _, err := marshalContent(contactContent("")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty contact: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(contactContent("nope")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("malformed contact: err = %v, want ErrInvalid", err)
	}
}

func TestMarshalContentPoll(t *testing.T) {
	b, kind, err := marshalContent(pollContent("lunch?", false, "pizza", "sushi", "tacos"))
	if err != nil {
		t.Fatalf("valid poll: %v", err)
	}
	if kind != "poll" {
		t.Fatalf("poll kind = %q, want poll", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip poll: %v", err)
	}
	p := out.GetPoll().GetPoll()
	if got := p.GetQuestion(); got != "lunch?" {
		t.Fatalf("roundtrip question = %q", got)
	}
	if len(p.GetOptions()) != 3 {
		t.Fatalf("roundtrip options = %d, want 3", len(p.GetOptions()))
	}
	// Option ids are normalized positionally, 1-based.
	for i, o := range p.GetOptions() {
		if want := uint32(i + 1); o.GetId() != want {
			t.Fatalf("option[%d].id = %d, want %d", i, o.GetId(), want)
		}
		if o.GetVotes() != 0 || o.GetMine() {
			t.Fatalf("stored option carries derived data: %+v", o)
		}
	}
	if p.GetClosed() {
		t.Fatalf("stored poll must start open")
	}

	// Validation: question is required and bounded.
	if _, _, err := marshalContent(pollContent("   ", false, "a", "b")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank question: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(pollContent(strings.Repeat("q", maxPollQuestionLen+1), false, "a", "b")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize question: err = %v, want ErrInvalid", err)
	}
	// Options: 2-10, non-blank, bounded.
	if _, _, err := marshalContent(pollContent("q?", false, "only")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("single option: err = %v, want ErrInvalid", err)
	}
	eleven := make([]string, 0, 11)
	for i := 0; i < 11; i++ {
		eleven = append(eleven, "opt")
	}
	if _, _, err := marshalContent(pollContent("q?", false, eleven...)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("eleven options: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(pollContent("q?", false, "a", " ")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank option: err = %v, want ErrInvalid", err)
	}
	if _, _, err := marshalContent(pollContent("q?", false, "a", strings.Repeat("o", maxPollOptionLen+1))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize option: err = %v, want ErrInvalid", err)
	}
	// 10 options is the accepted upper bound.
	if _, _, err := marshalContent(pollContent("q?", false, "a", "b", "c", "d", "e", "f", "g", "h", "i", "j")); err != nil {
		t.Fatalf("ten options: err = %v", err)
	}
	// Client-supplied votes/bogus ids are stripped and renumbered.
	clientVoted := pollContent("q?", false, "a", "b")
	clientVoted.GetPoll().GetPoll().GetOptions()[0].Votes = 999
	clientVoted.GetPoll().GetPoll().GetOptions()[0].Id = 42
	clientVoted.GetPoll().GetPoll().Closed = true
	clientVoted.GetPoll().GetPoll().TotalVotes = 7
	b, _, err = marshalContent(clientVoted)
	if err != nil {
		t.Fatalf("client-stamped poll: %v", err)
	}
	var re rpc.MessageContent
	if err := protojson.Unmarshal(b, &re); err != nil {
		t.Fatalf("unmarshal renumber: %v", err)
	}
	stored := re.GetPoll().GetPoll()
	if stored.GetClosed() || stored.GetTotalVotes() != 0 {
		t.Fatalf("client state leaked into storage: %+v", stored)
	}
	if stored.GetOptions()[0].GetId() != 1 || stored.GetOptions()[0].GetVotes() != 0 {
		t.Fatalf("options not stripped/renumbered: %+v", stored.GetOptions()[0])
	}
}

// TestResolveContentLocation pins that a location survives the send path.
//
// marshalContent has always handled this case; resolveContent -- which every
// send path actually calls -- did not, so a location fell to the default arm and
// was refused as "empty content" while the client shipped a LocationBubble, a
// sendLocation helper and a "location" outbox kind. Nothing failed loudly, so the
// gap survived. The kind assertion is the part that matters: an arm that
// resolved but stored the wrong kind would still render as the wrong bubble.
func TestResolveContentLocation(t *testing.T) {
	s := &Service{}

	b, kind, err := s.resolveContent(context.Background(), "owner", locationContent(51.5, -0.12, "London"))
	if err != nil {
		t.Fatalf("resolve location: %v", err)
	}
	if kind != "location" {
		t.Fatalf("kind = %q, want location", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal location: %v", err)
	}
	loc := out.GetLocation()
	if loc == nil {
		t.Fatalf("stored payload has no location: %s", b)
	}
	if loc.GetLatitude() != 51.5 || loc.GetLongitude() != -0.12 || loc.GetName() != "London" {
		t.Fatalf("location mangled: %+v", loc)
	}
}

// TestResolveContentLocationStillValidated guards the reason the arm is thin:
// there is no file to resolve, so marshalContent's bounds are the only check.
func TestResolveContentLocationStillValidated(t *testing.T) {
	s := &Service{}
	for _, tc := range []struct {
		name string
		in   *rpc.MessageContent
	}{
		{"lat out of range", locationContent(91, 0, "")},
		{"lng out of range", locationContent(0, 181, "")},
		{"oversize name", locationContent(0, 0, strings.Repeat("n", maxLocationNameLen+1))},
	} {
		if _, _, err := s.resolveContent(context.Background(), "owner", tc.in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", tc.name, err)
		}
	}
}

// TestResolveContentEmptyVersusUnsupported keeps the two default-arm failures
// distinct. One message for both is what made the missing Location arm read as
// a malformed payload instead of a missing feature.
func TestResolveContentEmptyVersusUnsupported(t *testing.T) {
	s := &Service{}
	_, _, err := s.resolveContent(context.Background(), "owner", nil)
	if err == nil || !strings.Contains(err.Error(), "empty content") {
		t.Fatalf("absent oneof: err = %v, want empty content", err)
	}

	// Built from binary, because that is how the gateway decodes. A oneof
	// carrying oneof field 11 -- a kind this build has no arm for -- leaves
	// GetType nil but preserves the bytes as unknown fields. protojson would
	// have refused the same payload outright, so the test has to use the
	// permissive decoder the real path uses.
	raw := []byte{0x5a, 0x02, 0x0a, 0x00} // field 11, LEN 2, inner field 1 LEN 0
	unknown := &rpc.MessageContent{}
	if err := proto.Unmarshal(raw, unknown); err != nil {
		t.Fatalf("build unknown-kind content: %v", err)
	}
	_, _, err = s.resolveContent(context.Background(), "owner", unknown)
	if err == nil || !strings.Contains(err.Error(), "unsupported content kind") {
		t.Fatalf("unknown kind: err = %v, want unsupported content kind", err)
	}
}
