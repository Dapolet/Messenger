package messages

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

func gifContent(file *rpc.File) *rpc.MessageContent {
	return &rpc.MessageContent{Type: &rpc.MessageContent_Gif{Gif: &rpc.GifContent{File: file}}}
}

func TestMarshalContentGif(t *testing.T) {
	file := fileID(rpc.MediaKind_MEDIA_KIND_VIDEO)
	b, kind, err := marshalContent(gifContent(file))
	if err != nil {
		t.Fatalf("valid gif: %v", err)
	}
	// The stored kind is what kindFromRow reads back, and an unrecognized kind
	// would be reported to clients as a text message.
	if kind != "gif" {
		t.Fatalf("gif kind = %q, want gif", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip gif: %v", err)
	}
	if out.GetGif().GetFile().GetId() != file.GetId() {
		t.Errorf("roundtrip file = %q, want %q", out.GetGif().GetFile().GetId(), file.GetId())
	}
}

func TestMarshalContentGifRequiresAFile(t *testing.T) {
	// Without this the message stored no file at all, and 0021's
	// file_accessible clause for 'gif' would have nothing to authorize.
	for name, c := range map[string]*rpc.MessageContent{
		"no file":       gifContent(nil),
		"empty file id": gifContent(&rpc.File{}),
		"no content":    {Type: &rpc.MessageContent_Gif{}},
	} {
		if _, _, err := marshalContent(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

// kb builds an inline keyboard message for the table tests below.
func kb(text string, rows [][]*rpc.KeyboardButton) *rpc.MessageContent {
	kr := make([]*rpc.KeyboardRow, 0, len(rows))
	for _, buttons := range rows {
		kr = append(kr, &rpc.KeyboardRow{Buttons: buttons})
	}
	return &rpc.MessageContent{Type: &rpc.MessageContent_InlineKeyboard{
		InlineKeyboard: &rpc.InlineKeyboardContent{
			Text:           &rpc.TextContent{Text: text},
			InlineKeyboard: kr,
		},
	}}
}

func btn(label, data string) *rpc.KeyboardButton {
	return &rpc.KeyboardButton{Text: label, CallbackData: data}
}

func TestMarshalContentInlineKeyboard(t *testing.T) {
	c := kb("Pick one", [][]*rpc.KeyboardButton{
		{btn("Yes", "a"), btn("No", "b")},
		{btn("Later", "c")},
	})
	b, kind, err := marshalContent(c)
	if err != nil {
		t.Fatalf("valid keyboard: %v", err)
	}
	// Deliberately "text": a new MESSAGE_KIND would make every client that has
	// not shipped an update render a bot reply as unknown content.
	if kind != "text" {
		t.Errorf("kind = %q, want text; inline keyboards are text bubbles with buttons", kind)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip: %v", err)
	}
	got := out.GetInlineKeyboard()
	if got.GetText().GetText() != "Pick one" {
		t.Errorf("text = %q, want it preserved", got.GetText().GetText())
	}
	if len(got.GetInlineKeyboard()) != 2 {
		t.Fatalf("rows = %d, want 2", len(got.GetInlineKeyboard()))
	}
	if len(got.GetInlineKeyboard()[0].GetButtons()) != 2 {
		t.Errorf("first row buttons = %d, want 2", len(got.GetInlineKeyboard()[0].GetButtons()))
	}
	// callback_data is the whole point of the button; losing it in storage
	// produces a button that presses and does nothing.
	if d := got.GetInlineKeyboard()[1].GetButtons()[0].GetCallbackData(); d != "c" {
		t.Errorf("callback_data = %q, want %q", d, "c")
	}
}

func TestInlineKeyboardLimits(t *testing.T) {
	// A bot is a third party whose webhook output reaches every member of a
	// chat, and its author chose neither the sizes nor the payload. Every case
	// here is a way a hostile or careless bot could use a keyboard to push
	// unbounded content into every client that renders it.
	rowsOf := func(n, buttonsPer int) [][]*rpc.KeyboardButton {
		out := make([][]*rpc.KeyboardButton, 0, n)
		for i := 0; i < n; i++ {
			row := make([]*rpc.KeyboardButton, 0, buttonsPer)
			for j := 0; j < buttonsPer; j++ {
				row = append(row, btn("L", "d"))
			}
			out = append(out, row)
		}
		return out
	}
	longLabel := strings.Repeat("x", maxButtonLabelLen+1)
	longData := strings.Repeat("d", maxCallbackDataLen+1)
	longText := strings.Repeat("t", maxTextLen+1)

	for name, c := range map[string]*rpc.MessageContent{
		"too many rows":     kb("hi", rowsOf(maxKeyboardRows+1, 1)),
		"no rows":           kb("hi", nil),
		"too many buttons":  kb("hi", rowsOf(1, maxButtonsPerRow+1)),
		"empty row":         kb("hi", [][]*rpc.KeyboardButton{{}}),
		"blank label":       kb("hi", [][]*rpc.KeyboardButton{{btn("   ", "d")}}),
		"label too long":    kb("hi", [][]*rpc.KeyboardButton{{btn(longLabel, "d")}}),
		"no callback_data":  kb("hi", [][]*rpc.KeyboardButton{{btn("L", "")}}),
		"data too long":     kb("hi", [][]*rpc.KeyboardButton{{btn("L", longData)}}),
		"empty text":        kb("   ", [][]*rpc.KeyboardButton{{btn("L", "d")}}),
		"text too long":     kb(longText, [][]*rpc.KeyboardButton{{btn("L", "d")}}),
		"nil button":        kb("hi", [][]*rpc.KeyboardButton{{nil}}),
		"nil keyboard":      {Type: &rpc.MessageContent_InlineKeyboard{}},
		"no content at all": {Type: &rpc.MessageContent_InlineKeyboard{InlineKeyboard: &rpc.InlineKeyboardContent{Text: &rpc.TextContent{Text: "hi"}}}},
	} {
		if _, _, err := marshalContent(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestInlineKeyboardBoundsAreInclusive(t *testing.T) {
	// The limits are only a limit if the boundary is accepted. maxKeyboardRows
	// and maxButtonsPerRow in particular are easy to get wrong by one, and an
	// off-by-one here is invisible until a bot's layout silently loses its last
	// row.
	rows := make([][]*rpc.KeyboardButton, 0, maxKeyboardRows)
	for i := 0; i < maxKeyboardRows; i++ {
		row := make([]*rpc.KeyboardButton, 0, maxButtonsPerRow)
		for j := 0; j < maxButtonsPerRow; j++ {
			row = append(row, btn("L", "d"))
		}
		rows = append(rows, row)
	}
	if _, _, err := marshalContent(kb("hi", rows)); err != nil {
		t.Errorf("exactly at both limits: %v, want accepted", err)
	}
	exact := btn(strings.Repeat("x", maxButtonLabelLen), strings.Repeat("d", maxCallbackDataLen))
	if _, _, err := marshalContent(kb("hi", [][]*rpc.KeyboardButton{{exact}})); err != nil {
		t.Errorf("label and callback_data exactly at their limits: %v, want accepted", err)
	}
}

func TestInlineKeyboardLabelIsTrimmedAndCountedInRunes(t *testing.T) {
	// The bound is about how much a human reads on a phone. Counting bytes would
	// make it 21 characters for a label in a non-Latin script, which is not what
	// maxButtonLabelLen means.
	label := strings.Repeat("é", maxButtonLabelLen)
	c := kb("hi", [][]*rpc.KeyboardButton{{btn(label, "d")}})
	b, _, err := marshalContent(c)
	if err != nil {
		t.Fatalf("%d accented runes rejected: %v; the limit is being counted in bytes", maxButtonLabelLen, err)
	}
	var out rpc.MessageContent
	if err := protojson.Unmarshal(b, &out); err != nil {
		t.Fatalf("roundtrip: %v", err)
	}
	if got := out.GetInlineKeyboard().GetInlineKeyboard()[0].GetButtons()[0].GetText(); got != label {
		t.Errorf("label was altered in storage")
	}
	// Surrounding whitespace is stripped so a bot cannot pad a label to make two
	// visually identical buttons.
	padded := kb("hi", [][]*rpc.KeyboardButton{{btn("  Go  ", "d")}})
	pb, _, err := marshalContent(padded)
	if err != nil {
		t.Fatalf("padded label: %v", err)
	}
	var pout rpc.MessageContent
	if err := protojson.Unmarshal(pb, &pout); err != nil {
		t.Fatalf("roundtrip: %v", err)
	}
	if got := pout.GetInlineKeyboard().GetInlineKeyboard()[0].GetButtons()[0].GetText(); got != "Go" {
		t.Errorf("label = %q, want it trimmed to %q", got, "Go")
	}
}

func TestInlineKeyboardRejectsOversizeTextEntities(t *testing.T) {
	// A keyboard must not be a way around the entity ceiling that a plain text
	// message is held to.
	ent := &rpc.TextEntity{Type: rpc.EntityType_ENTITY_TYPE_BOLD, Offset: 0, Length: 1}
	text := &rpc.TextContent{Text: "hello", Entities: make([]*rpc.TextEntity, maxTextEntities+1)}
	for i := range text.GetEntities() {
		text.Entities[i] = ent
	}
	c := &rpc.MessageContent{Type: &rpc.MessageContent_InlineKeyboard{
		InlineKeyboard: &rpc.InlineKeyboardContent{
			Text:           text,
			InlineKeyboard: []*rpc.KeyboardRow{{Buttons: []*rpc.KeyboardButton{btn("L", "d")}}},
		},
	}}
	if _, _, err := marshalContent(c); !errors.Is(err, ErrInvalid) {
		t.Errorf("oversize entity list: err = %v, want ErrInvalid", err)
	}
}

func TestKindFromRowCoversGif(t *testing.T) {
	// Without this case a stored GIF falls through to the default and is
	// reported as a text message, so the client renders an animation as an
	// empty bubble. The gap at 5 is only worth filling if this returns GIF.
	if got := kindFromRow("gif"); got != rpc.MessageKind_MESSAGE_KIND_GIF {
		t.Errorf("kindFromRow(\"gif\") = %v, want MESSAGE_KIND_GIF", got)
	}
}

func TestGifKindIsTheReservedSlot(t *testing.T) {
	// 5 was reserved in the first draft and never sent, so filling the gap is
	// free. If this ever changes, the value is on the wire and renumbering would
	// mean every deployed client and server disagreeing about what 5 was.
	if rpc.MessageKind_MESSAGE_KIND_GIF != 5 {
		t.Errorf("MESSAGE_KIND_GIF = %d, want 5; it was reserved and never sent, so the slot is safe to keep",
			rpc.MessageKind_MESSAGE_KIND_GIF)
	}
}

// TestResolveContentForRowTextAcceptsKeyboard is the gate on bot button edits.
//
// A keyboard is stored as kind "text" precisely so that clients which have never
// heard of one still render it. That decision means an edit to a keyboard arrives
// here with row.Kind == "text" and a keyboard on the right-hand side, which a
// strict text-only arm rejects -- and the bot is left with a button that cannot
// be answered in place, with an error naming a content mismatch rather than a
// missing feature.
func TestResolveContentForRowTextAcceptsKeyboard(t *testing.T) {
	row := &store.MessageRow{Kind: "text"}
	s := &Service{}

	for name, c := range map[string]*rpc.MessageContent{
		"text onto keyboard": textContent("plain"),
		"keyboard onto keyboard": kb("Next", [][]*rpc.KeyboardButton{
			{btn("Yes", "y"), btn("No", "n")},
		}),
	} {
		b, err := s.resolveContentForRow(context.Background(), "sender", row, c)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var out rpc.MessageContent
		if err := protojson.Unmarshal(b, &out); err != nil {
			t.Errorf("%s: roundtrip: %v", name, err)
		}
	}

	// Dropping the buttons by editing back to plain text is the other direction,
	// and it is how a bot retires a keyboard it no longer needs. Refusing it would
	// leave a stale menu attached to a message with no way to take it down.
	back := textContent("no more buttons")
	if _, err := s.resolveContentForRow(context.Background(), "sender", row, back); err != nil {
		t.Errorf("keyboard back to text: %v", err)
	}
}

// The relaxation above is for the text row only. A media message must still not
// become a keyboard, or a bot could swap a photo out from under the file-access
// check that authorised it.
func TestResolveContentForRowMediaStillRejectsKeyboard(t *testing.T) {
	s := &Service{files: fakeResolver{files: map[string]*rpc.File{}}}
	row := &store.MessageRow{Kind: "media"}
	_, err := s.resolveContentForRow(context.Background(), "sender", row,
		kb("hi", [][]*rpc.KeyboardButton{{btn("a", "b")}}))
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("media row edited as keyboard: err = %v, want ErrInvalid", err)
	}
}

// TestResolveContentGifChecksTheSniffedMime pins the check that keeps the gif arm
// honest. The file is re-resolved from the server's own row, so this is the one
// place a client could otherwise relabel any photo or video as an animation --
// and the only symptom would be a "GIF" that never moves.
func TestResolveContentGifChecksTheSniffedMime(t *testing.T) {
	id := "11111111-2222-3333-4444-555555555555"
	for name, tc := range map[string]struct {
		mime    string
		wantErr bool
	}{
		"gif":         {mime: "image/gif", wantErr: false},
		"jpeg photo":  {mime: "image/jpeg", wantErr: true},
		"png still":   {mime: "image/png", wantErr: true},
		"mp4 video":   {mime: "video/mp4", wantErr: true},
		"no mime row": {mime: "", wantErr: true},
		// A prefix match, not equality: image/gif is the only real value, but a
		// rejection here means the arm stops working for a cosmetic spelling
		// change rather than because anything is actually wrong.
		"suffixed": {mime: "image/gif; charset=binary", wantErr: false},
	} {
		resolver := fakeResolver{files: map[string]*rpc.File{
			id: {Id: id, Kind: rpc.MediaKind_MEDIA_KIND_PHOTO, Mime: tc.mime},
		}}
		s := &Service{files: resolver}

		// The client claims a gif MIME of its own; it must not be what is checked.
		clientContent := gifContent(&rpc.File{Id: id, Mime: "image/gif"})
		_, _, err := s.resolveContent(context.Background(), "owner", clientContent)

		if tc.wantErr {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%s (%q): err = %v, want ErrInvalid", name, tc.mime, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s (%q): err = %v, want nil", name, tc.mime, err)
		}
	}
}
