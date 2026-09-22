package messages

import (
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

func TestMarshalTextContent(t *testing.T) {
	if _, err := marshalTextContent(nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil content: err = %v, want ErrInvalid", err)
	}
	if _, err := marshalTextContent(&rpc.MessageContent{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty oneof: err = %v, want ErrInvalid", err)
	}
	if _, err := marshalTextContent(textContent("")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty text: err = %v, want ErrInvalid", err)
	}
	if _, err := marshalTextContent(textContent(strings.Repeat("x", maxTextLen+1))); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversize text: err = %v, want ErrInvalid", err)
	}

	b, err := marshalTextContent(textContent("hello"))
	if err != nil {
		t.Fatalf("valid text: err = %v", err)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("valid text: unmarshal back: %v", err)
	}
	if got := out.GetText().GetText(); got != "hello" {
		t.Fatalf("roundtrip text = %q, want %q", got, "hello")
	}

	// maxTextLen boundary is accepted.
	if _, err := marshalTextContent(textContent(strings.Repeat("y", maxTextLen))); err != nil {
		t.Fatalf("boundary text: err = %v", err)
	}
}
