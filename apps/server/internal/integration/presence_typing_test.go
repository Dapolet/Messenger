//go:build integration

package integration

// Presence and typing against the real Redis.
//
// Both services keep their state in Redis rather than PostgreSQL, so neither is
// exercised by the store tests, and both have a failure mode a unit test with a
// mocked client cannot see: presence is a *counter*, and a counter that is
// decremented without a matching increment silently drives a user offline while
// they are still connected. The tests below are mostly about counter arithmetic
// and TTL, since that is where the state actually lives.

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// newUID is a fresh opaque id. Presence and typing keys are plain strings, so
// these need not be real user rows -- which is also what lets the tests cover
// states (never connected, corrupt key) that a real user cannot reach.
func newUID(t *testing.T) string {
	t.Helper()
	return uuid.NewString()
}

// online reads the stored presence state, failing the test on a Redis error so a
// broken read is never mistaken for an absent key.
func (e *testEnv) presenceState(t *testing.T, uid string) presenceStateView {
	t.Helper()
	st, err := e.presence.Get(ctx, uid)
	if err != nil {
		t.Fatalf("presence.Get(%s): %v", uid, err)
	}
	return presenceStateView{Online: st.Online, LastSeenAt: st.LastSeenAt}
}

type presenceStateView struct {
	Online     bool
	LastSeenAt int64
}

func (e *testEnv) mustConnect(t *testing.T, uid string) bool {
	t.Helper()
	first, err := e.presence.Connect(ctx, uid)
	if err != nil {
		t.Fatalf("presence.Connect(%s): %v", uid, err)
	}
	return first
}

func (e *testEnv) mustDisconnect(t *testing.T, uid string, lastSeen int64) bool {
	t.Helper()
	offline, err := e.presence.Disconnect(ctx, uid, lastSeen)
	if err != nil {
		t.Fatalf("presence.Disconnect(%s): %v", uid, err)
	}
	return offline
}

func (e *testEnv) connCount(t *testing.T, uid string) int64 {
	t.Helper()
	n, err := e.rdb.Get(ctx, "presence:conns:"+uid).Int64()
	if err == redis.Nil {
		return 0
	}
	if err != nil {
		t.Fatalf("read conn counter for %s: %v", uid, err)
	}
	return n
}

func (e *testEnv) ttlOf(t *testing.T, key string) time.Duration {
	t.Helper()
	ttl, err := e.rdb.TTL(ctx, key).Result()
	if err != nil {
		t.Fatalf("TTL(%s): %v", key, err)
	}
	return ttl
}

// TestPresenceFirstConnectIsATransition: the first socket for a user is the one
// that flips them online. The caller uses this return value to decide whether to
// broadcast "came online" to their contacts, so getting it wrong is visible to
// everyone in the user's contact list.
func TestPresenceFirstConnectIsATransition(t *testing.T) {
	env := infra(t)
	uid := newUID(t)

	if first := env.mustConnect(t, uid); !first {
		t.Fatal("first Connect reported no transition, want online")
	}
	if got := env.presenceState(t, uid); !got.Online {
		t.Fatal("first Connect left the user offline")
	}
}

// TestPresenceSecondSocketIsNotATransition: a user with the app open in two
// windows (or on two devices) must not be announced as coming online twice.
func TestPresenceSecondSocketIsNotATransition(t *testing.T) {
	env := infra(t)
	uid := newUID(t)

	env.mustConnect(t, uid)
	if second := env.mustConnect(t, uid); second {
		t.Fatal("second Connect reported a transition, want none")
	}
	if got := env.connCount(t, uid); got != 2 {
		t.Fatalf("conn counter = %d, want 2", got)
	}
}

// TestPresenceOneOfTwoSocketsLeavingStaysOnline is the whole reason the service
// counts connections instead of storing a boolean: closing one window must not
// take the user offline while the other is still open.
func TestPresenceOneOfTwoSocketsLeavingStaysOnline(t *testing.T) {
	env := infra(t)
	uid := newUID(t)

	env.mustConnect(t, uid)
	env.mustConnect(t, uid)

	if offline := env.mustDisconnect(t, uid, 1); offline {
		t.Fatal("Disconnect with one socket still open reported offline")
	}
	if got := env.presenceState(t, uid); !got.Online {
		t.Fatal("user went offline while a socket was still connected")
	}
}

// TestPresenceLastSocketLeavingGoesOffline: the final disconnect is the one that
// records last-seen, which the contact list shows as "last seen ...".
func TestPresenceLastSocketLeavingGoesOffline(t *testing.T) {
	env := infra(t)
	uid := newUID(t)

	env.mustConnect(t, uid)
	env.mustConnect(t, uid)
	env.mustDisconnect(t, uid, 0)

	const lastSeen int64 = 1_700_000_000_000
	if offline := env.mustDisconnect(t, uid, lastSeen); !offline {
		t.Fatal("last Disconnect did not report offline")
	}

	got := env.presenceState(t, uid)
	if got.Online {
		t.Fatal("user still online after the last socket closed")
	}
	if got.LastSeenAt != lastSeen {
		t.Fatalf("last seen = %d, want the timestamp passed to Disconnect (%d)", got.LastSeenAt, lastSeen)
	}
}

// TestPresenceOfflineStateOutlivesTheOnlineLease: a user's last-seen must still
// be readable the next day, long after the online lease would have expired.
func TestPresenceOfflineStateOutlivesTheOnlineLease(t *testing.T) {
	env := infra(t)
	uid := newUID(t)

	env.mustConnect(t, uid)
	env.mustDisconnect(t, uid, 42)

	ttl := env.ttlOf(t, "presence:"+uid)
	// offlineTTL is 24h; a lease anywhere near the 75s online window would mean
	// "last seen" silently became "never seen" the next morning.
	if ttl < 23*time.Hour {
		t.Fatalf("offline presence TTL = %v, want ~24h so last-seen survives", ttl)
	}
}

// TestPresenceGetOnNeverSeenUserIsZeroNotAnError: a brand-new contact has no key
// at all. That must read as offline, not as an error the caller has to special
// case, or every contact list render would need a nil check.
func TestPresenceGetOnNeverSeenUserIsZeroNotAnError(t *testing.T) {
	env := infra(t)

	got := env.presenceState(t, newUID(t))

	if got.Online {
		t.Fatal("never-seen user reported online")
	}
	if got.LastSeenAt != 0 {
		t.Fatalf("never-seen user has last seen %d, want 0", got.LastSeenAt)
	}
}

// TestPresenceUnmatchedDisconnectMarksAnUnseenUserOffline pins a real defect.
//
// Disconnect decrements a key that was never incremented. Redis INCRBY -1 on a
// missing key creates it at -1, which is <= 0, so the service takes the "last
// socket left" branch: it deletes the counter and writes an offline state
// carrying the caller's lastSeen. A gateway that disconnects a user whose
// Connect was lost -- a crash between the two, or a duplicate close handler --
// therefore stamps a last-seen time on a user who was never online. The contact
// list then shows "last seen just now" for someone who has never connected.
func TestPresenceUnmatchedDisconnectMarksAnUnseenUserOffline(t *testing.T) {
	env := infra(t)
	uid := newUID(t)

	const bogusLastSeen int64 = 1_700_000_999_000
	if offline := env.mustDisconnect(t, uid, bogusLastSeen); !offline {
		t.Fatal("an unmatched Disconnect did not report a transition")
	}

	got := env.presenceState(t, uid)
	if got.LastSeenAt != bogusLastSeen {
		t.Fatalf("last seen = %d, want the fabricated %d from the unmatched disconnect",
			got.LastSeenAt, bogusLastSeen)
	}
	if got.Online {
		t.Fatal("user reported online after an unmatched Disconnect")
	}
}

// TestPresenceTouchKeepsTheLeaseAlive: the heartbeat must extend the online
// window, or every user drops off the contact list every 75 seconds despite
// holding a socket open.
func TestPresenceTouchKeepsTheLeaseAlive(t *testing.T) {
	env := infra(t)
	uid := newUID(t)

	env.mustConnect(t, uid)
	if err := env.presence.Touch(ctx, uid); err != nil {
		t.Fatalf("presence.Touch: %v", err)
	}

	ttl := env.ttlOf(t, "presence:"+uid)
	// onlineTTL is 75s. Well under that would mean a heartbeat is not renewing.
	if ttl <= 0 || ttl > 80*time.Second {
		t.Fatalf("online presence TTL = %v after Touch, want ~75s", ttl)
	}
	if got := env.presenceState(t, uid); !got.Online {
		t.Fatal("Touch left the user offline")
	}
}

func TestPresenceOnlineSetReportsOnlyOnlineUsers(t *testing.T) {
	env := infra(t)
	on1, on2, off := newUID(t), newUID(t), newUID(t)

	env.mustConnect(t, on1)
	env.mustConnect(t, on2)
	env.mustConnect(t, off)
	env.mustDisconnect(t, off, 0)

	got, err := env.presence.OnlineSet(ctx, []string{on1, on2, off, newUID(t)})
	if err != nil {
		t.Fatalf("OnlineSet: %v", err)
	}

	for _, uid := range []string{on1, on2} {
		if _, ok := got[uid]; !ok {
			t.Errorf("OnlineSet omitted online user %s", uid)
		}
	}
	if _, ok := got[off]; ok {
		t.Error("OnlineSet included an offline user")
	}
	if len(got) != 2 {
		t.Fatalf("OnlineSet returned %d users, want 2", len(got))
	}
}

// TestPresenceOnlineSetDeduplicates: a user signed in on three devices appears
// three times in a fan-out's recipient list. Reporting one entry per id keeps the
// caller's own dedup from having to be right.
func TestPresenceOnlineSetDeduplicates(t *testing.T) {
	env := infra(t)
	uid := newUID(t)
	env.mustConnect(t, uid)

	got, err := env.presence.OnlineSet(ctx, []string{uid, uid, uid})
	if err != nil {
		t.Fatalf("OnlineSet: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("OnlineSet returned %d entries for 3 copies of one id, want 1", len(got))
	}
}

func TestPresenceOnlineSetOnEmptyInput(t *testing.T) {
	env := infra(t)

	// A group with no members, or a fan-out with nothing to do. Must not issue a
	// Redis call with zero keys, which MGET rejects.
	got, err := env.presence.OnlineSet(ctx, nil)
	if err != nil {
		t.Fatalf("OnlineSet(nil): %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("OnlineSet(nil) returned %d entries, want 0", len(got))
	}
}

// TestPresenceOnlineSetIgnoresUnreadableState: one corrupt key must not fail the
// whole lookup, because the caller only needs to know who to skip.
func TestPresenceOnlineSetIgnoresUnreadableState(t *testing.T) {
	env := infra(t)
	good, bad := newUID(t), newUID(t)

	env.mustConnect(t, good)
	if err := env.rdb.Set(ctx, "presence:"+bad, "{not json", 30*time.Second).Err(); err != nil {
		t.Fatalf("seed corrupt state: %v", err)
	}

	got, err := env.presence.OnlineSet(ctx, []string{good, bad})
	if err != nil {
		t.Fatalf("OnlineSet with one corrupt key: %v", err)
	}
	if _, ok := got[good]; !ok {
		t.Error("OnlineSet omitted the healthy user because another key was corrupt")
	}
	if _, ok := got[bad]; ok {
		t.Error("OnlineSet included a user whose state could not be parsed")
	}
}

// TestPresenceConnCounterIsBoundedExpiry pins the counter's 1h TTL, which is the
// recovery path for a node that dies holding sockets: the counter expires, the
// next Connect sees 1 and re-announces the user as online. Worth knowing that
// this is deliberate rather than a leak.
func TestPresenceConnCounterIsBoundedExpiry(t *testing.T) {
	env := infra(t)
	uid := newUID(t)
	env.mustConnect(t, uid)

	ttl := env.ttlOf(t, "presence:conns:"+uid)
	// connKeyTTL is 1h. An unbounded counter is a memory leak on Redis, since one
	// key is written per user per install.
	if ttl <= 0 || ttl > time.Hour {
		t.Fatalf("conn counter TTL = %v, want ~1h", ttl)
	}
}

func (e *testEnv) mustType(t *testing.T, chatID, userID string) {
	t.Helper()
	if err := e.typing.Set(ctx, chatID, userID); err != nil {
		t.Fatalf("typing.Set: %v", err)
	}
}

func (e *testEnv) typingFlag(t *testing.T, chatID, userID string) bool {
	t.Helper()
	n, err := e.rdb.Exists(ctx, "typing:"+chatID+":"+userID).Result()
	if err != nil {
		t.Fatalf("read typing flag: %v", err)
	}
	return n == 1
}

// TestTypingFlagExpires pins the 5s TTL. The flag is what drives the "typing..."
// row, and it has to clear itself: a client that crashes mid-keystroke, or a stop
// event lost to a reconnect, would otherwise leave the indicator up forever.
func TestTypingFlagExpires(t *testing.T) {
	env := infra(t)
	chat, user := newUID(t), newUID(t)

	env.mustType(t, chat, user)

	ttl := env.ttlOf(t, "typing:"+chat+":"+user)
	if ttl <= 0 || ttl > 6*time.Second {
		t.Fatalf("typing flag TTL = %v, want ~5s", ttl)
	}
}

func TestTypingClearRemovesOnlyThatUser(t *testing.T) {
	env := infra(t)
	chat, mine, theirs := newUID(t), newUID(t), newUID(t)

	env.mustType(t, chat, mine)
	env.mustType(t, chat, theirs)
	if err := env.typing.Clear(ctx, chat, mine); err != nil {
		t.Fatalf("typing.Clear: %v", err)
	}

	if env.typingFlag(t, chat, mine) {
		t.Error("Clear left the caller's own flag up")
	}
	if !env.typingFlag(t, chat, theirs) {
		t.Error("Clear removed another user's flag")
	}
}

// TestTypingClearAllIsScopedToOneChat: a user who has finished typing in one
// conversation must keep their indicator in the others.
func TestTypingClearAllIsScopedToOneChat(t *testing.T) {
	env := infra(t)
	chatA, chatB, user := newUID(t), newUID(t), newUID(t)

	env.mustType(t, chatA, user)
	env.mustType(t, chatA, newUID(t))
	env.mustType(t, chatB, user)

	if err := env.typing.ClearAll(ctx, chatA); err != nil {
		t.Fatalf("typing.ClearAll: %v", err)
	}

	if env.typingFlag(t, chatA, user) {
		t.Error("ClearAll left a flag in the target chat")
	}
	if !env.typingFlag(t, chatB, user) {
		t.Error("ClearAll removed a flag from an unrelated chat")
	}
}

// TestTypingFlagsAreNeverPersisted: the service's whole point is that typing is
// transient. If any of this reached PostgreSQL it would be a privacy problem, so
// assert the flag is Redis-only.
func TestTypingFlagsAreNeverPersisted(t *testing.T) {
	env := infra(t)
	chat, user := newUID(t), newUID(t)

	env.mustType(t, chat, user)

	var n int
	err := env.db.Pool.QueryRow(ctx,
		`select count(*) from information_schema.tables
		 where table_schema = 'public' and table_name ilike '%typing%'`,
	).Scan(&n)
	if err != nil {
		t.Fatalf("look for a typing table: %v", err)
	}
	if n != 0 {
		t.Fatalf("found %d typing-related tables in PostgreSQL; typing must be Redis-only", n)
	}
}
