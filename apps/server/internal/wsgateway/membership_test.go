package wsgateway

import (
	"testing"
	"time"
)

func set(vals ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(vals))
	for _, v := range vals {
		m[v] = struct{}{}
	}
	return m
}

// setChatIDs is the reconciliation the membership reaper depends on: it decides
// both the resulting snapshot and the gained/lost counts that decide whether a
// socket has to be closed.
func TestSetChatIDs(t *testing.T) {
	cases := []struct {
		name       string
		from, to   []string
		want       []string
		wantGained int
		wantLost   int
	}{
		{name: "identical", from: []string{"a", "b"}, to: []string{"a", "b"}, want: []string{"a", "b"}},
		{name: "reordered only", from: []string{"a", "b"}, to: []string{"b", "a"}, want: []string{"a", "b"}},
		{
			name: "loses one", from: []string{"a", "b", "c"}, to: []string{"a", "c"},
			want: []string{"a", "c"}, wantLost: 1,
		},
		{
			name: "gains one", from: []string{"a"}, to: []string{"a", "b"},
			want: []string{"a", "b"}, wantGained: 1,
		},
		{
			name: "swapped", from: []string{"a", "b"}, to: []string{"b", "c"},
			want: []string{"b", "c"}, wantGained: 1, wantLost: 1,
		},
		{name: "emptied", from: []string{"a", "b"}, to: nil, want: nil, wantLost: 2},
		{name: "populated from empty", from: nil, to: []string{"a"}, want: []string{"a"}, wantGained: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{chatIDs: set(tc.from...)}
			// Hold the original map reference: the reaper must mutate in place
			// so pointers already read under the gateway lock stay valid.
			before := c.chatIDs

			gained, lost := c.setChatIDs(set(tc.to...))

			if gained != tc.wantGained || lost != tc.wantLost {
				t.Errorf("gained/lost = %d/%d, want %d/%d", gained, lost, tc.wantGained, tc.wantLost)
			}
			if len(c.chatIDs) != len(tc.want) {
				t.Fatalf("len(chatIDs) = %d, want %d (%v)", len(c.chatIDs), len(tc.want), c.chatIDs)
			}
			for _, id := range tc.want {
				if !c.hasChat(id) {
					t.Errorf("missing expected chat %q", id)
				}
			}
			// Anything the snapshot used to hold and the refresh no longer
			// reports must be gone.
			stillWanted := set(tc.to...)
			for id := range before {
				if _, keep := stillWanted[id]; !keep && c.hasChat(id) {
					t.Errorf("stale chat %q survived reconciliation", id)
				}
			}
		})
	}
}

// A refresh that reports no change must report zero delta, because that is what
// suppresses a needless socket close for every connected client.
func TestSetChatIDsStableReportsNoDelta(t *testing.T) {
	c := &Client{chatIDs: set("a", "b", "c")}
	for i := 0; i < 3; i++ {
		gained, lost := c.setChatIDs(set("c", "a", "b"))
		if gained != 0 || lost != 0 {
			t.Fatalf("iteration %d: gained/lost = %d/%d, want 0/0", i, gained, lost)
		}
	}
	if len(c.chatIDs) != 3 {
		t.Fatalf("len = %d, want 3", len(c.chatIDs))
	}
}

func TestHasChat(t *testing.T) {
	c := &Client{chatIDs: set("a")}
	if !c.hasChat("a") {
		t.Error("hasChat(a) = false, want true")
	}
	if c.hasChat("b") {
		t.Error("hasChat(b) = true, want false")
	}
	// A client with no snapshot yet must not be treated as entitled to
	// everything.
	empty := &Client{}
	if empty.hasChat("a") {
		t.Error("empty snapshot entitled the client to a chat")
	}
}

// jitter must keep the sweep inside [d/2, d) — varying enough to break
// lockstep, but never exceeding d, since d is the advertised staleness bound.
func TestJitter(t *testing.T) {
	const d = 30 * time.Second
	lo, hi := d/2, d
	seen := make(map[time.Duration]struct{})
	for i := 0; i < 200; i++ {
		got := jitter(d)
		if got < lo || got >= hi {
			t.Fatalf("jitter(%v) = %v, want within [%v, %v)", d, got, lo, hi)
		}
		seen[got] = struct{}{}
	}
	// It must actually vary, otherwise it defeats the purpose.
	if len(seen) < 2 {
		t.Errorf("jitter produced a single value %v; sweeps would stay in lockstep", seen)
	}
}

// The reaper interval is the bound on how long a revoked member keeps receiving
// traffic, so pin it to a deliberate value rather than letting it drift.
func TestMembershipReaperIntervalIsBounded(t *testing.T) {
	if membershipReaperInterval > 60*time.Second {
		t.Errorf("reaper interval %v is too long to bound a stale membership window", membershipReaperInterval)
	}
	if membershipReaperInterval < time.Second {
		t.Errorf("reaper interval %v is too short to be worth the queries", membershipReaperInterval)
	}
}
