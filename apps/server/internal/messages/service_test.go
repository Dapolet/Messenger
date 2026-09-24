package messages

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"morse/server/internal/rpc"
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
