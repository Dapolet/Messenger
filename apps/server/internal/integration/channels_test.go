//go:build integration

package integration

// Channel views and discussion replies against the real database.
//
// The three properties worth testing are that a view cannot be inflated, that a
// reply cannot fork or vanish, and that both are refused outside a channel. Each
// is a thing that passes a happy-path test and fails in production, usually in
// the direction of a number that is too high or a discussion that is missing
// half its replies.

import (
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/chats"
	"bloom/server/internal/messages"
	"bloom/server/internal/perms"
	"bloom/server/internal/rpc"
)

// channelWith creates a channel owned by owner, with the given subscribers.
func (e *testEnv) channelWith(t *testing.T, ownerID string, memberIDs ...string) *chats.DTO {
	t.Helper()
	dto, err := e.chats.CreateGroup(ctx, ownerID, chats.CreateGroupReq{
		Title:     "Test Channel",
		Kind:      "channel",
		MemberIDs: memberIDs,
	})
	if err != nil {
		t.Fatalf("CreateGroup(channel): %v", err)
	}
	return dto
}

// post sends a message into a channel as an admin, returning its id. Only admins
// and owners may post to a channel, which is the broadcast rule the perms layer
// enforces.
func (e *testEnv) post(t *testing.T, authorID, chatID, text string) string {
	t.Helper()
	msg, created, err := e.messages.Send(ctx, authorID, textReq(chatID, uuid.NewString(), text))
	if err != nil || !created {
		t.Fatalf("post to channel: created=%v err=%v", created, err)
	}
	return msg.GetId()
}

// A view is counted once and the counter matches the rows behind it.
func TestViewIsCountedOnce(t *testing.T) {
	env := infra(t)
	owner, viewer := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, viewer.ID)
	post := env.post(t, owner.ID, ch.ID, "announcement")

	counted, total, err := env.messages.RecordView(ctx, viewer.ID, ch.ID, post)
	if err != nil {
		t.Fatalf("RecordView: %v", err)
	}
	if !counted || total != 1 {
		t.Errorf("first view: counted=%v total=%d, want true/1", counted, total)
	}

	// The same viewer again, from a retry or a second device, must not move it.
	counted, total, err = env.messages.RecordView(ctx, viewer.ID, ch.ID, post)
	if err != nil {
		t.Fatalf("repeat RecordView: %v", err)
	}
	if counted {
		t.Error("a repeat view reported counted=true")
	}
	if total != 1 {
		t.Errorf("total = %d after a repeat view, want 1", total)
	}
	if n := env.viewRows(t, ch.ID, post); n != 1 {
		t.Errorf("message_views holds %d rows, want 1", n)
	}
	if got := env.postViewCount(t, ch.ID, post); got != 1 {
		t.Errorf("messages.view_count = %d, want 1", got)
	}
}

// Distinct viewers each count once, so the total is people rather than events.
func TestViewsCountDistinctViewers(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	viewers := []string{env.newUser(t).ID, env.newUser(t).ID, env.newUser(t).ID}
	ch := env.channelWith(t, owner.ID, append(viewers, owner.ID)...)
	post := env.post(t, owner.ID, ch.ID, "announcement")

	for _, v := range viewers {
		if _, _, err := env.messages.RecordView(ctx, v, ch.ID, post); err != nil {
			t.Fatalf("RecordView(%s): %v", v, err)
		}
	}
	// Each viewer twice, to prove the second pass changes nothing.
	for _, v := range viewers {
		env.messages.RecordView(ctx, v, ch.ID, post)
	}
	if got := env.postViewCount(t, ch.ID, post); got != 3 {
		t.Errorf("view_count = %d, want 3", got)
	}
	if n := env.viewRows(t, ch.ID, post); n != 3 {
		t.Errorf("message_views holds %d rows, want 3", n)
	}
}

// The counter must not drift from the rows it summarizes. These are written in
// one statement, and the assertion is that nothing — a failed update, a retry, a
// concurrent writer — can leave them disagreeing.
func TestViewCounterMatchesRowsUnderConcurrency(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	const viewers = 8
	ids := make([]string, 0, viewers)
	for i := 0; i < viewers; i++ {
		ids = append(ids, env.newUser(t).ID)
	}
	ch := env.channelWith(t, owner.ID, ids...)
	post := env.post(t, owner.ID, ch.ID, "announcement")

	// Every viewer fires three beacons concurrently: the repeats must be absorbed
	// by the primary key rather than by anything coordinating in Go.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, id := range ids {
		wg.Add(1)
		go func(uid string) {
			defer wg.Done()
			<-start
			for i := 0; i < 3; i++ {
				if _, _, err := env.messages.RecordView(ctx, uid, ch.ID, post); err != nil {
					t.Errorf("RecordView: %v", err)
					return
				}
			}
		}(id)
	}
	close(start)
	wg.Wait()

	rows := env.viewRows(t, ch.ID, post)
	total := env.postViewCount(t, ch.ID, post)
	if rows != viewers {
		t.Errorf("message_views holds %d rows, want %d", rows, viewers)
	}
	if total != viewers {
		t.Errorf("view_count = %d, want %d; the counter drifted from the rows", total, viewers)
	}
	if total != rows {
		t.Errorf("view_count = %d but %d view rows exist; the two disagree", total, rows)
	}
}

// A view beacon against a message that does not exist must not be counted, and
// against a deleted one must not either.
func TestViewOfMissingOrDeletedPostFails(t *testing.T) {
	env := infra(t)
	owner, viewer := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, viewer.ID)
	post := env.post(t, owner.ID, ch.ID, "announcement")

	if _, _, err := env.messages.RecordView(ctx, viewer.ID, ch.ID, uuid.NewString()); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("viewing an unknown post = %v, want ErrNotFound", err)
	}
	// A post from a different conversation must not be viewable through this one.
	other := env.groupWith(t, owner.ID, viewer.ID)
	foreign := env.post(t, owner.ID, other.ID, "group message")
	if _, _, err := env.messages.RecordView(ctx, viewer.ID, ch.ID, foreign); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("viewing a post from another chat = %v, want ErrNotFound", err)
	}
	if got := env.postViewCount(t, ch.ID, post); got != 0 {
		t.Errorf("view_count = %d, want 0; a failed view was counted", got)
	}
}

// Views are a channel concept. Counting them on a group message would be a
// number nobody can act on, so the operation is refused rather than silently
// accepted.
func TestViewIsRefusedOutsideAChannel(t *testing.T) {
	env := infra(t)
	owner, viewer := env.newUser(t), env.newUser(t)
	group := env.groupWith(t, owner.ID, viewer.ID)
	post := env.post(t, owner.ID, group.ID, "group message")

	if _, _, err := env.messages.RecordView(ctx, viewer.ID, group.ID, post); !errors.Is(err, messages.ErrInvalid) {
		t.Errorf("viewing a group message = %v, want ErrInvalid", err)
	}
	if got := env.postViewCount(t, group.ID, post); got != 0 {
		t.Errorf("view_count = %d on a group message, want 0", got)
	}
}

// A non-member cannot record a view. The view row is keyed by (post, viewer), so
// without this a stranger could add themselves to the viewer set of a post they
// have never been shown.
func TestViewRequiresMembership(t *testing.T) {
	env := infra(t)
	owner, stranger := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID)
	post := env.post(t, owner.ID, ch.ID, "announcement")

	if _, _, err := env.messages.RecordView(ctx, stranger.ID, ch.ID, post); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("a stranger recorded a view: %v, want ErrNotFound", err)
	}
	if got := env.postViewCount(t, ch.ID, post); got != 0 {
		t.Errorf("view_count = %d, want 0", got)
	}
}

// The broadcast rule: a subscriber may read a channel but not post to it, and
// everybody's ability to reply lives in the thread instead. If this stops
// holding, the channel is just a group.
func TestChannelSubscribersCannotPostButCanRead(t *testing.T) {
	env := infra(t)
	owner, sub := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, sub.ID)
	post := env.post(t, owner.ID, ch.ID, "announcement")

	if _, _, err := env.messages.Send(ctx, sub.ID, textReq(ch.ID, uuid.NewString(), "let me in")); !errors.Is(err, messages.ErrForbidden) {
		t.Errorf("a subscriber posted to the channel: %v, want ErrForbidden", err)
	}
	// Reading still works, and so does recording a view, which is the whole
	// reason to be subscribed.
	if _, _, err := env.messages.RecordView(ctx, sub.ID, ch.ID, post); err != nil {
		t.Errorf("a subscriber could not record a view: %v", err)
	}
}

// An explicit CanPost grant overrides the channel's rank floor. The perms layer
// expresses this as a floor rather than a removal precisely so this case works.
func TestChannelPostGrantOverridesRankFloor(t *testing.T) {
	env := infra(t)
	owner, sub := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, sub.ID)
	env.setPerms(t, ch.ID, owner.ID, sub.ID, []string{string(perms.CanPost)}, nil)

	if _, created, err := env.messages.Send(ctx, sub.ID, textReq(ch.ID, uuid.NewString(), "allowed")); err != nil || !created {
		t.Errorf("an explicit CanPost grant did not enable posting: created=%v err=%v", created, err)
	}
}

// A reply is a message in the channel, tagged with the post it answers. It is not
// a conversation of its own, and that is the property everything else here rests
// on: a discussion cannot be missing, cannot fork, and cannot appear in the chat
// list as a private conversation nobody remembers joining.
func TestFirstReplyLandsInTheChannel(t *testing.T) {
	env := infra(t)
	owner, commenter := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, commenter.ID)
	post := env.post(t, owner.ID, ch.ID, "the announcement body")

	if got, err := env.db.ReplyCount(ctx, ch.ID, post); err != nil || got != 0 {
		t.Fatalf("ReplyCount before any reply = %d, %v; want 0", got, err)
	}

	req := textReq("", uuid.NewString(), "first!")
	msg, count, created, err := env.messages.Comment(ctx, commenter.ID, ch.ID, post, req)
	if err != nil || !created {
		t.Fatalf("Comment: created=%v err=%v", created, err)
	}
	if msg.GetConversationId() != ch.ID {
		t.Errorf("reply landed in %s, want the channel %s", msg.GetConversationId(), ch.ID)
	}
	if msg.GetThreadRootId() != post {
		t.Errorf("reply names post %q, want %q", msg.GetThreadRootId(), post)
	}
	if count != 1 {
		t.Errorf("comment_count = %d, want 1", count)
	}

	// The reply is served by the ordinary channel read path. No separate read
	// surface is needed to find it, which is the point of it being a channel
	// message rather than a thread.
	rows, err := env.db.ListMessagesBefore(ctx, ch.ID, 1<<62, 50)
	if err != nil {
		t.Fatalf("reading the channel: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("channel holds %d messages, want 2 (the post and its reply)", len(rows))
	}
	// Newest first, so the reply is rows[0] and the post it answers is rows[1].
	// The tag is what distinguishes them; a client cannot infer it from order,
	// because any number of messages can land between a post and its first reply.
	if rows[0].ThreadRootID == nil || *rows[0].ThreadRootID != post {
		t.Errorf("the newer channel message is not tagged as a reply to %s", post)
	}
	if rows[1].ThreadRootID != nil {
		t.Errorf("the post itself is tagged as a reply to %v", *rows[1].ThreadRootID)
	}

	// And it is reachable as a reply too, oldest first.
	replies, err := env.db.ListReplies(ctx, ch.ID, post, 1<<62, 50)
	if err != nil {
		t.Fatalf("ListReplies: %v", err)
	}
	if len(replies) != 1 || replies[0].ID != msg.GetId() {
		t.Errorf("ListReplies = %d rows, want the one reply", len(replies))
	}
}

// A post's reply count is counted from the channel's own messages, so it cannot
// drift, and it is right for any member rather than only for participants.
func TestPostCarriesReplyCount(t *testing.T) {
	env := infra(t)
	owner, a, b := env.newUser(t), env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, a.ID, b.ID)
	post := env.post(t, owner.ID, ch.ID, "discussion please")

	page, _, err := env.messages.List(ctx, ch.ID, 1<<62, 50, owner.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	// Newest first, so look the post up by id rather than assuming a position.
	// Replies now share the channel's stream with posts, which is exactly why an
	// index is the wrong way to find one.
	if got := env.pageMessage(t, page, post).GetCommentCount(); got != 0 {
		t.Errorf("an unreplied post reports %d replies, want 0", got)
	}
	// A post is not a reply, and a client must be able to tell the difference
	// without inspecting sequence numbers.
	if got := env.pageMessage(t, page, post).GetThreadRootId(); got != "" {
		t.Errorf("a post reports thread_root_id %q, want empty", got)
	}

	if _, _, _, err := env.messages.Comment(ctx, a.ID, ch.ID, post, textReq("", uuid.NewString(), "one")); err != nil {
		t.Fatalf("first reply: %v", err)
	}
	_, count, _, err := env.messages.Comment(ctx, b.ID, ch.ID, post, textReq("", uuid.NewString(), "two"))
	if err != nil {
		t.Fatalf("second reply: %v", err)
	}
	if count != 2 {
		t.Errorf("the write reported %d replies, want 2", count)
	}

	page, _, err = env.messages.List(ctx, ch.ID, 1<<62, 50, owner.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if got := env.pageMessage(t, page, post).GetCommentCount(); got != 2 {
		t.Errorf("comment_count = %d, want 2", got)
	}
	// Derived, not stored, so it is equally right for a viewer who never replied.
	page, _, err = env.messages.List(ctx, ch.ID, 1<<62, 50, a.ID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if got := env.pageMessage(t, page, post).GetCommentCount(); got != 2 {
		t.Errorf("comment_count for a replier = %d, want 2", got)
	}
}

// Replies arriving at the same instant all land under the same post, and the
// count the last of them reports is the true total. The old design needed an
// advisory lock to stop two commenters forking a thread into two; this one gets
// it free from the channel row lock the insert already takes.
func TestConcurrentRepliesAllLand(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	commenters := []string{env.newUser(t).ID, env.newUser(t).ID, env.newUser(t).ID, env.newUser(t).ID}
	ch := env.channelWith(t, owner.ID, commenters...)
	post := env.post(t, owner.ID, ch.ID, "discussion please")

	var (
		wg    sync.WaitGroup
		start = make(chan struct{})
		mu    sync.Mutex
		max   int
	)
	for i, uid := range commenters {
		wg.Add(1)
		go func(n int, who string) {
			defer wg.Done()
			<-start
			_, count, _, err := env.messages.Comment(ctx, who, ch.ID, post,
				textReq("", uuid.NewString(), "reply from a concurrent reader"))
			if err != nil {
				t.Errorf("Comment %d: %v", n, err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if count > max {
				max = count
			}
		}(i, uid)
	}
	close(start)
	wg.Wait()

	if got, err := env.db.ReplyCount(ctx, ch.ID, post); err != nil || got != len(commenters) {
		t.Errorf("post has %d replies (%v), want %d", got, err, len(commenters))
	}
	// The highest count any writer observed is the final total. Nobody reported a
	// number that later turned out to be wrong, because each count is read back
	// inside its own writer's transaction rather than bumped from a local guess.
	if max != len(commenters) {
		t.Errorf("the largest reported count was %d, want %d", max, len(commenters))
	}
}

// A replyer's client_message_id still deduplicates, because a retried reply must
// not appear twice.
func TestReplyIsIdempotent(t *testing.T) {
	env := infra(t)
	owner, commenter := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, commenter.ID)
	post := env.post(t, owner.ID, ch.ID, "discussion please")

	req := textReq("", uuid.NewString(), "only once")
	first, _, created, err := env.messages.Comment(ctx, commenter.ID, ch.ID, post, req)
	if err != nil || !created {
		t.Fatalf("first reply: created=%v err=%v", created, err)
	}
	again, count, created, err := env.messages.Comment(ctx, commenter.ID, ch.ID, post, req)
	if err != nil {
		t.Fatalf("retried reply: %v", err)
	}
	if created {
		t.Error("a retried reply reported created=true")
	}
	if again.GetId() != first.GetId() {
		t.Errorf("retry returned %s, want the original %s", again.GetId(), first.GetId())
	}
	if count != 1 {
		t.Errorf("a retried reply reported count %d, want 1", count)
	}
	if got, _ := env.db.ReplyCount(ctx, ch.ID, post); got != 1 {
		t.Errorf("post has %d replies after a retry, want 1", got)
	}
}

// A subscriber who cannot post to the channel can still reply, because that is
// the entire point of a broadcast channel's discussion. This is the case the
// perms layer keeps CanComment out of the channel's rank floor for.
func TestSubscriberCanReplyWithoutCanPost(t *testing.T) {
	env := infra(t)
	owner, sub := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, sub.ID)
	post := env.post(t, owner.ID, ch.ID, "discussion please")

	if _, _, err := env.messages.Send(ctx, sub.ID, textReq(ch.ID, uuid.NewString(), "broadcast")); !errors.Is(err, messages.ErrForbidden) {
		t.Fatalf("a subscriber posted to the channel: %v, want ErrForbidden", err)
	}
	if _, _, _, err := env.messages.Comment(ctx, sub.ID, ch.ID, post,
		textReq("", uuid.NewString(), "a reply under the post")); err != nil {
		t.Errorf("a subscriber could not reply: %v", err)
	}
}

// A reply is only a channel feature, and only under a post in that channel. The
// second half matters: otherwise a caller could attach a reply to any message id
// they can name, including one from a private chat.
//
// A reply to a reply is also refused, which is what keeps a discussion one level
// deep and the root lookup an equality test rather than a recursive walk.
func TestReplyIsRefusedOutsideAChannelOrAcrossChats(t *testing.T) {
	env := infra(t)
	owner, member := env.newUser(t), env.newUser(t)
	group := env.groupWith(t, owner.ID, member.ID)
	groupPost := env.post(t, owner.ID, group.ID, "group message")
	ch := env.channelWith(t, owner.ID, member.ID)
	env.post(t, owner.ID, ch.ID, "channel post")

	if _, _, _, err := env.messages.Comment(ctx, member.ID, group.ID, groupPost,
		textReq("", uuid.NewString(), "reply")); !errors.Is(err, messages.ErrInvalid) {
		t.Errorf("replying in a group = %v, want ErrInvalid", err)
	}
	if _, _, _, err := env.messages.Comment(ctx, member.ID, ch.ID, groupPost,
		textReq("", uuid.NewString(), "reply")); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("replying under a message from another chat = %v, want ErrNotFound", err)
	}
	if _, _, _, err := env.messages.Comment(ctx, member.ID, ch.ID, uuid.NewString(),
		textReq("", uuid.NewString(), "reply")); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("replying under an unknown post = %v, want ErrNotFound", err)
	}

	// A reply is not a post, so it cannot itself be replied to.
	post := env.post(t, owner.ID, ch.ID, "replyable")
	reply, _, _, err := env.messages.Comment(ctx, member.ID, ch.ID, post, textReq("", uuid.NewString(), "first"))
	if err != nil {
		t.Fatalf("first reply: %v", err)
	}
	if _, _, _, err := env.messages.Comment(ctx, member.ID, ch.ID, reply.GetId(),
		textReq("", uuid.NewString(), "nested")); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("replying to a reply = %v, want ErrNotFound", err)
	}
	if got, _ := env.db.ReplyCount(ctx, ch.ID, post); got != 1 {
		t.Errorf("post has %d replies after a rejected nested reply, want 1", got)
	}
}

// A non-member cannot reply or read a discussion.
func TestReplyRequiresMembership(t *testing.T) {
	env := infra(t)
	owner, stranger := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID)
	post := env.post(t, owner.ID, ch.ID, "announcement")
	if _, _, _, err := env.messages.Comment(ctx, owner.ID, ch.ID, post, textReq("", uuid.NewString(), "mine")); err != nil {
		t.Fatalf("Comment: %v", err)
	}

	if _, _, _, err := env.messages.Comment(ctx, stranger.ID, ch.ID, post,
		textReq("", uuid.NewString(), "let me in")); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("a stranger replied: %v, want ErrNotFound", err)
	}
	if _, err := env.messages.ListReplies(ctx, stranger.ID, ch.ID, post, 1<<62, 50); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("a stranger read a discussion: %v, want ErrNotFound", err)
	}
}

// Switching discussions off blocks new replies but leaves the existing ones
// readable. Making the toggle destructive would be a trap: nobody reads "turn
// discussions off" as "delete what people already wrote".
func TestDiscussionsDisabledBlocksNewRepliesButKeepsThemReadable(t *testing.T) {
	env := infra(t)
	owner, sub := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, sub.ID)
	post := env.post(t, owner.ID, ch.ID, "discussion please")
	env.messages.Comment(ctx, sub.ID, ch.ID, post, textReq("", uuid.NewString(), "before"))

	if err := env.messages.SetDiscussions(ctx, owner.ID, ch.ID, false); err != nil {
		t.Fatalf("SetDiscussions(false): %v", err)
	}

	// A member who does hold CanComment is refused anyway, and refused with the
	// dedicated error rather than a permission failure, so a client can give the
	// real reason instead of "you are not allowed".
	_, _, _, err := env.messages.Comment(ctx, sub.ID, ch.ID, post, textReq("", uuid.NewString(), "during"))
	if !errors.Is(err, messages.ErrDiscussionsDisabled) {
		t.Errorf("reply with discussions off = %v, want ErrDiscussionsDisabled", err)
	}
	if errors.Is(err, messages.ErrForbidden) {
		t.Error("a disabled discussion reported as forbidden; this user does hold CanComment")
	}
	if got, _ := env.db.ReplyCount(ctx, ch.ID, post); got != 1 {
		t.Errorf("a blocked reply still landed: count = %d, want 1", got)
	}

	// An admin is refused too. The switch governs the surface, not the rank.
	if _, _, _, err := env.messages.Comment(ctx, owner.ID, ch.ID, post, textReq("", uuid.NewString(), "admin too")); !errors.Is(err, messages.ErrDiscussionsDisabled) {
		t.Errorf("an admin reply with discussions off = %v, want ErrDiscussionsDisabled", err)
	}
	// And the owner can still turn them back on, so the toggle cannot self-lock.
	if err := env.messages.SetDiscussions(ctx, owner.ID, ch.ID, true); err != nil {
		t.Errorf("re-enabling after an admin was blocked: %v", err)
	}
	if _, _, _, err := env.messages.Comment(ctx, sub.ID, ch.ID, post, textReq("", uuid.NewString(), "after")); err != nil {
		t.Errorf("reply after re-enabling: %v", err)
	}
	if got, _ := env.db.ReplyCount(ctx, ch.ID, post); got != 2 {
		t.Errorf("count = %d, want 2", got)
	}
}

// Reading a discussion needs membership but no particular permission, and it
// keeps working while new replies are switched off.
func TestListRepliesNeedsOnlyMembership(t *testing.T) {
	env := infra(t)
	owner, sub := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, sub.ID)
	post := env.post(t, owner.ID, ch.ID, "discussion please")
	env.messages.Comment(ctx, sub.ID, ch.ID, post, textReq("", uuid.NewString(), "one"))
	if err := env.messages.SetDiscussions(ctx, owner.ID, ch.ID, false); err != nil {
		t.Fatalf("SetDiscussions(false): %v", err)
	}

	replies, err := env.messages.ListReplies(ctx, sub.ID, ch.ID, post, 1<<62, 50)
	if err != nil {
		t.Fatalf("ListReplies with discussions off: %v", err)
	}
	if len(replies) != 1 {
		t.Errorf("read %d replies with discussions off, want the 1 that exists", len(replies))
	}
}

// Only an admin may switch discussions. A subscriber is refused, and the refusal
// is a permission failure rather than a not-found: they are a member, so hiding
// the chat's existence would be pointless.
func TestSetDiscussionsRequiresAdmin(t *testing.T) {
	env := infra(t)
	owner, sub := env.newUser(t), env.newUser(t)
	group := env.groupWith(t, owner.ID, sub.ID)
	ch := env.channelWith(t, owner.ID, sub.ID)

	if err := env.messages.SetDiscussions(ctx, sub.ID, ch.ID, false); !errors.Is(err, messages.ErrForbidden) {
		t.Errorf("a subscriber switched discussions off: %v, want ErrForbidden", err)
	}
	if err := env.messages.SetDiscussions(ctx, sub.ID, group.ID, false); !errors.Is(err, messages.ErrForbidden) {
		t.Errorf("a subscriber switched discussions in a group: %v, want ErrForbidden", err)
	}
	// The toggle is a channel feature, so a group refuses it even for an owner: a
	// group has no broadcast surface to quiet.
	if err := env.messages.SetDiscussions(ctx, owner.ID, group.ID, false); !errors.Is(err, messages.ErrInvalid) {
		t.Errorf("switching discussions in a group = %v, want ErrInvalid", err)
	}
	if err := env.messages.SetDiscussions(ctx, owner.ID, ch.ID, false); err != nil {
		t.Errorf("an owner could not switch discussions off: %v", err)
	}
}

// The channel info payload is where the client learns the discussions switch, so
// it has to track the setting rather than always reporting the default. A client
// that read a stale "on" would offer a reply box that the server refuses.
func TestChatInfoReportsDiscussionsState(t *testing.T) {
	env := infra(t)
	owner := env.newUser(t)
	ch := env.channelWith(t, owner.ID)

	info, err := env.chats.Info(ctx, owner.ID, ch.ID, 0, 0)
	if err != nil {
		t.Fatalf("channel info: %v", err)
	}
	if !info.DiscussionsEnabled {
		t.Error("a new channel reports discussions disabled; want enabled by default")
	}

	if err := env.messages.SetDiscussions(ctx, owner.ID, ch.ID, false); err != nil {
		t.Fatalf("switch discussions off: %v", err)
	}
	info, err = env.chats.Info(ctx, owner.ID, ch.ID, 0, 0)
	if err != nil {
		t.Fatalf("channel info after switch off: %v", err)
	}
	if info.DiscussionsEnabled {
		t.Error("info still reports discussions enabled after being switched off")
	}

	// A group has no posts to hang a discussion off, so the field stays on and
	// the client simply does not render the control for that kind.
	group := env.groupWith(t, owner.ID)
	groupInfo, err := env.chats.Info(ctx, owner.ID, group.ID, 0, 0)
	if err != nil {
		t.Fatalf("group info: %v", err)
	}
	if !groupInfo.DiscussionsEnabled {
		t.Error("a group reports discussions disabled; the field is meaningless there")
	}
}

// A deleted post stops being viewable. A reply deleted on its own stops being
// counted and leaves the expansion, but does not affect its siblings — a deleted
// reply is a hole in the list, not a reason to empty it.
func TestDeletedPostLosesViewsAndDeletedRepliesStopCounting(t *testing.T) {
	env := infra(t)
	owner, commenter := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, commenter.ID)
	post := env.post(t, owner.ID, ch.ID, "discussion please")
	env.messages.RecordView(ctx, commenter.ID, ch.ID, post)
	env.messages.Comment(ctx, commenter.ID, ch.ID, post, textReq("", uuid.NewString(), "a reply"))

	if _, err := env.db.SoftDeleteMessage(ctx, ch.ID, post); err != nil {
		t.Fatalf("SoftDeleteMessage: %v", err)
	}
	if _, _, err := env.messages.RecordView(ctx, commenter.ID, ch.ID, post); !errors.Is(err, messages.ErrNotFound) {
		t.Errorf("viewing a deleted post = %v, want ErrNotFound", err)
	}

	live := env.post(t, owner.ID, ch.ID, "second post")
	env.messages.Comment(ctx, commenter.ID, ch.ID, live, textReq("", uuid.NewString(), "kept"))
	dead, _, _, err := env.messages.Comment(ctx, commenter.ID, ch.ID, live, textReq("", uuid.NewString(), "removed"))
	if err != nil {
		t.Fatalf("second reply: %v", err)
	}
	if _, err := env.db.SoftDeleteMessage(ctx, ch.ID, dead.GetId()); err != nil {
		t.Fatalf("SoftDeleteMessage(reply): %v", err)
	}
	if got, _ := env.db.ReplyCount(ctx, ch.ID, live); got != 1 {
		t.Errorf("count = %d after deleting one of two replies, want 1", got)
	}
	replies, err := env.db.ListReplies(ctx, ch.ID, live, 1<<62, 50)
	if err != nil {
		t.Fatalf("ListReplies: %v", err)
	}
	if len(replies) != 1 || replies[0].ID == dead.GetId() {
		t.Errorf("ListReplies returned %d rows, want only the live reply", len(replies))
	}
}

// ---- helpers -------------------------------------------------------------------------------

// pageMessage finds a message by id in a page returned by List.
//
// It exists because List is newest-first and replies now share a channel's stream
// with posts, so a test cannot reach a post by index. Failing loudly beats
// returning a zero value that would make a count assertion pass for the wrong
// reason.
func (e *testEnv) pageMessage(t *testing.T, page []*rpc.Message, id string) *rpc.Message {
	t.Helper()
	for _, m := range page {
		if m.GetId() == id {
			return m
		}
	}
	t.Fatalf("message %s is not in the page", id)
	return nil
}

func (e *testEnv) viewRows(t *testing.T, chatID, messageID string) int {
	t.Helper()
	var n int
	if err := e.db.Pool.QueryRow(ctx,
		`select count(*) from message_views where conversation_id = $1::uuid and message_id = $2::uuid`,
		chatID, messageID).Scan(&n); err != nil {
		t.Fatalf("viewRows: %v", err)
	}
	return n
}

func (e *testEnv) postViewCount(t *testing.T, chatID, messageID string) int {
	t.Helper()
	var n int
	if err := e.db.Pool.QueryRow(ctx,
		`select view_count from messages where conversation_id = $1::uuid and id = $2::uuid`,
		chatID, messageID).Scan(&n); err != nil {
		t.Fatalf("postViewCount: %v", err)
	}
	return n
}

// A reply creates no conversation at all, and claims no reply_to_seq.
//
// Both halves used to be bugs worth a test. The old design spawned a group chat
// per post, which needed an owner row and which put a conversation into a
// broadcast channel's reach. And a reply in a different conversation could not
// name its post through reply_to_seq — that column means "a message in this same
// conversation" — so it had to be left empty, with channel_threads carrying the
// real link instead. Now the link is thread_root_id and there is no second
// conversation, so reply_to_seq stays empty for the same underlying reason: the
// post's sequence belongs to a different stream.
func TestReplyCreatesNoConversationAndNoStrayReplyTo(t *testing.T) {
	env := infra(t)
	owner, commenter := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, commenter.ID)
	post := env.post(t, owner.ID, ch.ID, "a post worth discussing")

	var before int
	if err := env.db.Pool.QueryRow(ctx,
		`select count(*) from conversations`).Scan(&before); err != nil {
		t.Fatalf("counting conversations: %v", err)
	}

	msg, _, _, err := env.messages.Comment(ctx, commenter.ID, ch.ID, post,
		textReq("", uuid.NewString(), "first!"))
	if err != nil {
		t.Fatalf("Comment: %v", err)
	}

	var after int
	if err := env.db.Pool.QueryRow(ctx,
		`select count(*) from conversations`).Scan(&after); err != nil {
		t.Fatalf("counting conversations: %v", err)
	}
	if after != before {
		t.Errorf("a reply created a conversation: %d -> %d", before, after)
	}
	if msg.GetReplyToSeq() != 0 {
		t.Errorf("reply has reply_to_seq=%d, want 0: the post's seq belongs to the channel stream", msg.GetReplyToSeq())
	}
	if msg.GetThreadRootId() != post {
		t.Errorf("reply has thread_root_id=%q, want %q", msg.GetThreadRootId(), post)
	}
}

// A retry that matched an existing reply must report the same count the first
// attempt reported. The count is read back in the writer's own transaction rather
// than bumped, so a duplicate send cannot make a client believe the post gained
// a reply.
func TestReplyRetryReportsUnchangedCount(t *testing.T) {
	env := infra(t)
	owner, commenter := env.newUser(t), env.newUser(t)
	ch := env.channelWith(t, owner.ID, commenter.ID)
	post := env.post(t, owner.ID, ch.ID, "count me")

	body := textReq("", uuid.NewString(), "exactly once")
	_, first, _, err := env.messages.Comment(ctx, commenter.ID, ch.ID, post, body)
	if err != nil {
		t.Fatalf("first reply: %v", err)
	}
	_, retry, created, err := env.messages.Comment(ctx, commenter.ID, ch.ID, post, body)
	if err != nil {
		t.Fatalf("retried reply: %v", err)
	}
	if created {
		t.Fatal("retry reported created=true")
	}
	if first != retry {
		t.Errorf("retry saw comment_count=%d, first saw %d; a retry must not add one",
			retry, first)
	}
}
