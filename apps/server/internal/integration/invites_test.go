//go:build integration

package integration

// Invite links and join requests against the real database.
//
// The property under test throughout is that a link's use count means something.
// Everything else in this file is downstream of that: a max_uses of 1 must admit
// exactly one person even if six people follow the link at once, an approval must
// count the use it consumes, and a revoked link must admit nobody. A link that
// leaks a use is a link that quietly stops working for the group, and the only
// symptom is a support report from somebody whose invite went dead.

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"morse/server/internal/chats"
	"morse/server/internal/store"
)

// A stranger following an open link becomes a member, the use is counted, and
// member_count moves in the same step.
func TestInviteRedeemAddsMemberAndCountsUse(t *testing.T) {
	env := infra(t)
	owner, stranger := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID)

	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{Label: "open", RequiresApproval: false})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	if len(token) < 40 {
		t.Errorf("token is %d chars, too short to be 256 bits of entropy", len(token))
	}

	res, err := env.chats.RedeemInvite(ctx, stranger.ID, token)
	if err != nil {
		t.Fatalf("RedeemInvite: %v", err)
	}
	if res.Pending {
		t.Error("an open link put the applicant in the approval queue")
	}
	if res.Chat == nil {
		t.Fatal("RedeemInvite returned no chat for a successful join")
	}
	if role, err := env.db.GetMemberRole(ctx, chat.ID, stranger.ID); err != nil || role != "member" {
		t.Errorf("redeemer's role = %q (err %v), want member", role, err)
	}
	if n := env.memberCount(t, chat.ID); n != 2 {
		t.Errorf("member_count = %d, want 2", n)
	}
	links, err := env.db.ListLiveInviteLinks(ctx, chat.ID)
	if err != nil || len(links) != 1 {
		t.Fatalf("ListLiveInviteLinks: %d links, err %v; want 1", len(links), err)
	}
	if links[0].UseCount != 1 {
		t.Errorf("use_count = %d, want 1", links[0].UseCount)
	}
}

// The token must be unguessable, and the database must not be able to give it
// back. Both halves matter: a short token is guessable, and a stored plaintext
// turns a database read into a way in.
func TestInviteTokenIsNotStoredInPlaintext(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	chat := env.groupWith(t, owner.ID)

	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: false})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	var stored []byte
	if err := env.db.Pool.QueryRow(ctx,
		`select token_hash from invite_links where conversation_id = $1::uuid`, chat.ID).Scan(&stored); err != nil {
		t.Fatalf("select token_hash: %v", err)
	}
	if strings.Contains(string(stored), token) {
		t.Fatal("the token appears verbatim in token_hash; the token is stored in plaintext")
	}
	if len(stored) != 32 {
		t.Errorf("token_hash is %d bytes, want 32 (sha256)", len(stored))
	}
}

// A single-use link admits one person. The rest get the same not-found error a
// wrong token gets, because a link that is exhausted must not be usable as an
// oracle for whether a particular token was ever valid.
func TestInviteMaxUsesIsEnforced(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	chat := env.groupWith(t, owner.ID)
	one := 1
	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: false, MaxUses: &one})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}

	first := env.newUser(t)
	if _, err := env.chats.RedeemInvite(ctx, first.ID, token); err != nil {
		t.Fatalf("first RedeemInvite: %v", err)
	}
	second := env.newUser(t)
	if _, err := env.chats.RedeemInvite(ctx, second.ID, token); !errors.Is(err, chats.ErrNotFound) {
		t.Errorf("second RedeemInvite = %v, want ErrNotFound on an exhausted link", err)
	}
	if n := env.memberCount(t, chat.ID); n != 2 {
		t.Errorf("member_count = %d, want 2 (only the first redeemer joined)", n)
	}
}

// The concurrency case for max_uses. Six people follow a one-use link at the same
// instant and exactly one gets in. This is the assertion that the consume and the
// membership add share a transaction: run them in separate transactions, or check
// the count before claiming it, and this fails intermittently in production.
func TestInviteSingleUseAdmitsOneUnderConcurrency(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	chat := env.groupWith(t, owner.ID)
	one := 1
	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: false, MaxUses: &one})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}

	const racers = 6
	var (
		wg      sync.WaitGroup
		start   = make(chan struct{})
		mu      sync.Mutex
		joined  int
		refused int
	)
	for i := 0; i < racers; i++ {
		u := env.newUser(t)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := env.chats.RedeemInvite(ctx, u.ID, token)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				joined++
			case errors.Is(err, chats.ErrNotFound):
				refused++
			default:
				t.Errorf("unexpected redeem error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if joined != 1 {
		t.Errorf("%d racers joined through a one-use link, want exactly 1", joined)
	}
	if refused != racers-1 {
		t.Errorf("refused = %d, want %d", refused, racers-1)
	}
	if n := env.memberCount(t, chat.ID); n != 2 {
		t.Errorf("member_count = %d, want 2 (owner plus one winner)", n)
	}
}

// Every unusable-link outcome must look identical from outside, or the endpoint
// becomes a probe for which links a group has issued.
func TestInviteDeadLinksAreIndistinguishable(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	chat := env.groupWith(t, owner.ID)
	stranger := env.newUser(t)

	_, revokedToken, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: false})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	links, err := env.db.ListLiveInviteLinks(ctx, chat.ID)
	if err != nil || len(links) != 1 {
		t.Fatalf("ListLiveInviteLinks: %v", err)
	}
	if err := env.chats.RevokeInviteLink(ctx, owner.ID, chat.ID, links[0].ID); err != nil {
		t.Fatalf("RevokeInviteLink: %v", err)
	}

	// 60s is the shortest expiry the service accepts, so an expiry this short has
	// to be written directly; the point being tested is the error, not the
	// service's minimum.
	_, expiredToken, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: false})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	if _, err := env.db.Pool.Exec(ctx,
		`update invite_links set expires_at = now() - interval '1 second' where conversation_id = $1::uuid`,
		chat.ID); err != nil {
		t.Fatalf("expire links: %v", err)
	}

	for name, token := range map[string]string{
		"revoked":  revokedToken,
		"expired":  expiredToken,
		"nonsense": uuid.NewString() + "not-a-real-token",
	} {
		_, err := env.chats.RedeemInvite(ctx, stranger.ID, token)
		if !errors.Is(err, chats.ErrNotFound) {
			t.Errorf("redeeming a %s link = %v, want ErrNotFound", name, err)
		}
	}
	if n := env.memberCount(t, chat.ID); n != 1 {
		t.Errorf("member_count = %d, want 1; a dead link admitted somebody", n)
	}
}

// Redeeming a link you are already in is a no-op that must not burn a use,
// because following your own invite should not cost one of its limited uses on
// nobody.
func TestInviteRedeemByMemberDoesNotConsumeUse(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	two := 2
	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: false, MaxUses: &two})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}

	res, err := env.chats.RedeemInvite(ctx, member.ID, token)
	if err != nil {
		t.Fatalf("RedeemInvite: %v", err)
	}
	if !res.AlreadyMember {
		t.Error("AlreadyMember = false for a member following their own link")
	}
	links, _ := env.db.ListLiveInviteLinks(ctx, chat.ID)
	if links[0].UseCount != 0 {
		t.Errorf("use_count = %d, want 0; redeeming while already a member consumed a use", links[0].UseCount)
	}
}

// An approval-gated link creates a request and no membership. The applicant's
// chat id is returned so a client can name the group it is waiting on.
func TestJoinRequestIsQueuedNotGranted(t *testing.T) {
	env := infra(t)
	owner, applicant := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID)

	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	res, err := env.chats.RedeemInvite(ctx, applicant.ID, token)
	if err != nil {
		t.Fatalf("RedeemInvite: %v", err)
	}
	if !res.Pending {
		t.Fatal("an approval-gated link granted membership instead of queuing a request")
	}
	if res.Chat != nil {
		t.Error("a pending applicant was handed a chat DTO")
	}
	if res.ChatID != chat.ID {
		t.Errorf("ChatID = %q, want %q so the client can name the group", res.ChatID, chat.ID)
	}
	if _, err := env.db.GetMemberRole(ctx, chat.ID, applicant.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("applicant role lookup = %v, want ErrNotFound; they were admitted", err)
	}
	if n := env.memberCount(t, chat.ID); n != 1 {
		t.Errorf("member_count = %d, want 1; a pending request granted membership", n)
	}
	// A pending application must not have consumed the link's use: the use belongs
	// to the approval, not the application.
	links, _ := env.db.ListLiveInviteLinks(ctx, chat.ID)
	if links[0].UseCount != 0 {
		t.Errorf("use_count = %d, want 0; applying consumed a use before approval", links[0].UseCount)
	}

	queue, err := env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0)
	if err != nil {
		t.Fatalf("ListJoinRequests: %v", err)
	}
	if len(queue) != 1 {
		t.Fatalf("queue has %d entries, want 1", len(queue))
	}
	if queue[0].UserID != applicant.ID {
		t.Errorf("queue entry is for %s, want %s", queue[0].UserID, applicant.ID)
	}
	if queue[0].Username == "" {
		t.Error("queue entry has no username, so an admin cannot recognise the applicant")
	}
}

// Approval is the whole point of the gate: it grants membership, counts the use,
// moves the member_count, and empties the queue, or none of it happened.
func TestJoinRequestApprovalGrantsMembership(t *testing.T) {
	env := infra(t)
	owner, applicant := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID)
	one := 1
	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true, MaxUses: &one})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	if _, err := env.chats.RedeemInvite(ctx, applicant.ID, token); err != nil {
		t.Fatalf("RedeemInvite: %v", err)
	}
	queue, err := env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0)
	if err != nil || len(queue) != 1 {
		t.Fatalf("ListJoinRequests: %d entries, err %v", len(queue), err)
	}

	// The decision returns the applicant, because the HTTP layer notifies them
	// directly rather than through the member list, and an approved user who is
	// never told they were approved simply never sees the group.
	got, err := env.chats.DecideJoinRequest(ctx, owner.ID, chat.ID, queue[0].ID, true)
	if err != nil {
		t.Fatalf("DecideJoinRequest(approve): %v", err)
	}
	if got != applicant.ID {
		t.Errorf("DecideJoinRequest returned applicant %s, want %s", got, applicant.ID)
	}
	if role, err := env.db.GetMemberRole(ctx, chat.ID, applicant.ID); err != nil || role != "member" {
		t.Errorf("applicant role = %q (err %v), want member", role, err)
	}
	if n := env.memberCount(t, chat.ID); n != 2 {
		t.Errorf("member_count = %d, want 2", n)
	}
	links, _ := env.db.ListLiveInviteLinks(ctx, chat.ID)
	if links[0].UseCount != 1 {
		t.Errorf("use_count = %d, want 1; approval did not consume the link", links[0].UseCount)
	}
	// The approved link is now spent, so nobody else gets in through it.
	latecomer := env.newUser(t)
	if _, err := env.chats.RedeemInvite(ctx, latecomer.ID, token); !errors.Is(err, chats.ErrNotFound) {
		t.Errorf("redeeming a spent link = %v, want ErrNotFound", err)
	}
	if queue, _ := env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0); len(queue) != 0 {
		t.Errorf("queue still has %d entries after approval", len(queue))
	}
}

// Rejection grants nothing and leaves the link spendable.
func TestJoinRequestRejectionGrantsNothing(t *testing.T) {
	env := infra(t)
	owner, applicant := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID)
	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	env.chats.RedeemInvite(ctx, applicant.ID, token)
	queue, _ := env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0)

	if _, err := env.chats.DecideJoinRequest(ctx, owner.ID, chat.ID, queue[0].ID, false); err != nil {
		t.Fatalf("DecideJoinRequest(reject): %v", err)
	}
	if _, err := env.db.GetMemberRole(ctx, chat.ID, applicant.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("rejected applicant role = %v, want ErrNotFound", err)
	}
	if n := env.memberCount(t, chat.ID); n != 1 {
		t.Errorf("member_count = %d, want 1", n)
	}
	links, _ := env.db.ListLiveInviteLinks(ctx, chat.ID)
	if links[0].UseCount != 0 {
		t.Errorf("use_count = %d, want 0; a rejection consumed a use", links[0].UseCount)
	}
}

// A request cannot be decided twice. An admin who clicks approve twice, or two
// admins clicking at once, must produce one membership and one use, not two.
func TestJoinRequestCannotBeDecidedTwice(t *testing.T) {
	env := infra(t)
	owner, admin, applicant := env.newUser(t), env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, admin.ID)
	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	env.chats.RedeemInvite(ctx, applicant.ID, token)
	queue, _ := env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0)
	reqID := queue[0].ID

	if _, err := env.chats.DecideJoinRequest(ctx, owner.ID, chat.ID, reqID, true); err != nil {
		t.Fatalf("first approval: %v", err)
	}
	if _, err := env.chats.DecideJoinRequest(ctx, owner.ID, chat.ID, reqID, true); !errors.Is(err, chats.ErrNotFound) {
		t.Errorf("second approval = %v, want ErrNotFound", err)
	}
	if n := env.memberCount(t, chat.ID); n != 3 {
		t.Errorf("member_count = %d, want 3; a request was decided twice", n)
	}
}

// A rejected applicant may apply again, and the queue gets exactly one row for
// them rather than a second one — an admin should not have to sift duplicates.
func TestReapplyAfterRejectionReopensOneRequest(t *testing.T) {
	env := infra(t)
	owner, applicant := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID)
	_, token, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	env.chats.RedeemInvite(ctx, applicant.ID, token)
	queue, _ := env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0)
	env.chats.DecideJoinRequest(ctx, owner.ID, chat.ID, queue[0].ID, false)

	if _, err := env.chats.RedeemInvite(ctx, applicant.ID, token); err != nil {
		t.Fatalf("re-applying: %v", err)
	}
	queue, err = env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0)
	if err != nil {
		t.Fatalf("ListJoinRequests: %v", err)
	}
	if len(queue) != 1 {
		t.Errorf("queue has %d entries after re-applying, want 1", len(queue))
	}
}

// Applying twice while already pending is idempotent, so a client retrying does
// not produce a duplicate or an error.
func TestApplyTwiceIsIdempotent(t *testing.T) {
	env := infra(t)
	owner, applicant := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID)
	_, token, _ := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true})
	env.chats.RedeemInvite(ctx, applicant.ID, token)
	if _, err := env.chats.RedeemInvite(ctx, applicant.ID, token); err != nil {
		t.Fatalf("second application: %v", err)
	}
	queue, _ := env.chats.ListJoinRequests(ctx, owner.ID, chat.ID, 0, 0)
	if len(queue) != 1 {
		t.Errorf("queue has %d entries after applying twice, want 1", len(queue))
	}
}

// Minting and reviewing links are permissioned. A plain member must not be able
// to mint a link into a group they do not run.
func TestInvitePermissionsAreEnforced(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	chat := env.groupWith(t, owner.ID, member.ID)
	stranger := env.newUser(t)

	if _, _, err := env.chats.CreateInviteLink(ctx, member.ID, chat.ID,
		chats.CreateInviteLinkReq{}); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("a plain member minted a link: %v, want ErrForbidden", err)
	}
	if _, err := env.chats.ListInviteLinks(ctx, member.ID, chat.ID); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("a plain member listed links: %v, want ErrForbidden", err)
	}
	if _, err := env.chats.ListJoinRequests(ctx, member.ID, chat.ID, 0, 0); !errors.Is(err, chats.ErrForbidden) {
		t.Errorf("a plain member read the approval queue: %v, want ErrForbidden", err)
	}
	// A non-member must not be able to read the queue either. The service returns
	// ErrNotMember where a member gets ErrForbidden, which is deliberate: the two
	// are the same answer at the boundary that matters, because groupErr maps both
	// to one 403 body. Asserting a specific sentinel here would pin down an
	// internal distinction the design deliberately does not expose.
	if _, err := env.chats.ListJoinRequests(ctx, stranger.ID, chat.ID, 0, 0); err == nil {
		t.Error("a stranger read the approval queue")
	} else if !errors.Is(err, chats.ErrForbidden) && !errors.Is(err, chats.ErrNotMember) {
		t.Errorf("stranger queue read = %v, want a membership failure", err)
	}

	// The owner can.
	if _, _, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true}); err != nil {
		t.Errorf("the owner could not mint a link: %v", err)
	}
}

// A request id belonging to another chat must not be decidable through this
// chat's authority, even by someone who could decide it in its own chat.
func TestJoinRequestIsScopedToItsChat(t *testing.T) {
	env := infra(t)
	owner, other, applicant := env.newUser(t), env.newUser(t), env.newUser(t)
	mine := env.groupWith(t, owner.ID)
	theirs := env.groupWith(t, other.ID)

	_, token, err := env.chats.CreateInviteLink(ctx, other.ID, theirs.ID,
		chats.CreateInviteLinkReq{RequiresApproval: true})
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	env.chats.RedeemInvite(ctx, applicant.ID, token)
	queue, _ := env.chats.ListJoinRequests(ctx, other.ID, theirs.ID, 0, 0)

	if _, err := env.chats.DecideJoinRequest(ctx, owner.ID, mine.ID, queue[0].ID, true); !errors.Is(err, chats.ErrNotFound) {
		t.Errorf("deciding across chats = %v, want ErrNotFound", err)
	}
	if _, err := env.db.GetMemberRole(ctx, theirs.ID, applicant.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a cross-chat decision granted membership: %v", err)
	}
}

// Validation: a link with an impossible use count or an absurd expiry is
// rejected at the boundary rather than stored.
func TestCreateInviteLinkValidatesBounds(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	chat := env.groupWith(t, owner.ID)

	zero, huge, negative := 0, chats.MaxInviteUses+1, -5
	tiny, forever := 1, 10*365*24*3600
	long := strings.Repeat("x", chats.MaxInviteLabel+1)
	for name, req := range map[string]chats.CreateInviteLinkReq{
		"zero uses":       {MaxUses: &zero},
		"huge uses":       {MaxUses: &huge},
		"negative uses":   {MaxUses: &negative},
		"expiry too soon": {ExpiresInSeconds: &tiny},
		"expiry too far":  {ExpiresInSeconds: &forever},
		"label too long":  {Label: long},
	} {
		if _, _, err := env.chats.CreateInviteLink(ctx, owner.ID, chat.ID, req); !errors.Is(err, chats.ErrInvalid) {
			t.Errorf("%s was accepted, want ErrInvalid", name)
		}
	}
}
