package messages

import (
	"testing"

	"bloom/server/internal/rpc"
)

// TestKindFromRowCoversStoredKinds keeps storedKinds honest. storedKinds is the
// hand-maintained list the httpserver package checks its search filter against,
// so if it omits a kind the column can actually hold, that omission becomes a
// silent 400 on GET /v1/search/messages?kind=... instead of a failing test here.
//
// Every entry must map to a distinct non-TEXT enum value, which is what proves
// kindFromRow grew a case for it rather than falling through to the default.
func TestKindFromRowCoversStoredKinds(t *testing.T) {
	// "text" is the documented default rather than a case in the switch, so it
	// is the one entry allowed to resolve to TEXT.
	for _, kind := range storedKinds {
		if kind == "text" {
			continue
		}
		got := kindFromRow(kind)
		if got == rpc.MessageKind_MESSAGE_KIND_TEXT {
			t.Errorf("kind %q falls through to TEXT; kindFromRow has no case for it", kind)
		}
	}
}

// TestUnknownKindStillDegradesToText pins the documented behaviour for rows
// written before a kind existed, so adding a kind never changes how an unknown
// stored value renders.
func TestUnknownKindStillDegradesToText(t *testing.T) {
	for _, kind := range []string{"", "service", "nonsense"} {
		if got := kindFromRow(kind); got != rpc.MessageKind_MESSAGE_KIND_TEXT {
			t.Errorf("kindFromRow(%q) = %v, want TEXT", kind, got)
		}
	}
}

// TestStoredMessageKindsIsACopy guards the exported accessor: a caller that
// mutated the returned slice would corrupt the package-level list for every
// other caller, including the test above.
func TestStoredMessageKindsIsACopy(t *testing.T) {
	got := StoredMessageKinds()
	got[0] = "mutated"
	if again := StoredMessageKinds(); again[0] == "mutated" {
		t.Error("StoredMessageKinds returned an alias of the package-level slice")
	}
}
