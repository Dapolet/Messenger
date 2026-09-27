//go:build e2e

package e2e

import (
	"testing"

	"github.com/google/uuid"

	"bloom/server/internal/rpc"
)

// sendPoll queues a poll message over the websocket.
func sendPoll(c *wsClient, reqID, chatID, question string, opts ...string) {
	poll := &rpc.Poll{Question: question}
	for i, o := range opts {
		poll.Options = append(poll.Options, &rpc.PollOption{Text: o, Id: uint32(i + 1)})
	}
	c.send(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_SendMessage{
			SendMessage: &rpc.SendMessage{
				ConversationId:  chatID,
				ClientMessageId: uuid.NewString(),
				Content: &rpc.MessageContent{
					Type: &rpc.MessageContent_Poll{Poll: &rpc.PollContent{Poll: poll}},
				},
			},
		},
	})
}

// vote sends a VoteMessage (optionID is 1-based; remove withdraws).
func vote(c *wsClient, reqID, chatID, messageID string, optionID uint32, remove bool) {
	c.send(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_VoteMessage{VoteMessage: &rpc.VoteMessage{
			ConversationId: chatID,
			MessageId:      messageID,
			OptionId:       optionID,
			Remove:         remove,
		}},
	})
}

// closePoll sends the creator-only ClosePoll command.
func closePoll(c *wsClient, reqID, chatID, messageID string) {
	c.send(&rpc.ClientEnvelope{
		RequestId: reqID,
		Msg: &rpc.ClientEnvelope_ClosePoll{ClosePoll: &rpc.ClosePoll{
			ConversationId: chatID,
			MessageId:      messageID,
		}},
	})
}

// pollSnapshot waits for the PollUpdated broadcast for messageID and returns
// its poll snapshot with conversation/message ids sanity-checked.
func pollSnapshot(t *testing.T, c *wsClient, messageID string) *rpc.Poll {
	t.Helper()
	ev := c.receive(func(env *rpc.ServerEnvelope) bool {
		pu := env.GetPollUpdated()
		return pu != nil && pu.GetMessageId() == messageID
	}, envelopeTimeout)
	if ev == nil {
		t.Fatalf("timed out waiting for PollUpdated id=%s", messageID)
	}
	pu := ev.GetPollUpdated()
	if pu.GetConversationId() == "" {
		t.Fatalf("PollUpdated missing conversation id: %+v", pu)
	}
	return pu.GetPoll()
}

// optionIDs collapses the snapshot to option_id -> votes.
func optionIDs(p *rpc.Poll) map[uint32]int {
	out := map[uint32]int{}
	for _, o := range p.GetOptions() {
		out[o.GetId()] = int(o.GetVotes())
	}
	return out
}

// assertNoMineOnBroadcast fails if any option carries the observer's own vote;
// broadcasts are count-only exactly like MessageReacted.
func assertNoMineOnBroadcast(t *testing.T, p *rpc.Poll) {
	t.Helper()
	for _, o := range p.GetOptions() {
		if o.GetMine() {
			t.Fatalf("poll broadcast carries mine: %+v", o)
		}
	}
}

func TestPollWireJourney(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "poll-alice-"+uuid.NewString()[:8]+"@bloom.test", "poll-alice")
	bob := s.signUp(t, "poll-bob-"+uuid.NewString()[:8]+"@bloom.test", "poll-bob")
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	if a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil ||
		b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil {
		t.Fatal("timed out waiting for Hello")
	}

	// Prime the fresh chat channel (first publish races subscription).
	sendText(a, "poll-prime", chatID, "prime")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("prime ack missing")
	}

	// Alice creates the poll; Bob's fanout carries the kind + content.
	sendPoll(a, "poll-send", chatID, "lunch?", "pizza", "sushi")
	ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if ack == nil || ack.GetAck().GetSeq() != 2 || ack.GetAck().GetConversationId() != chatID {
		t.Fatalf("poll send ack = %+v", ack.GetAck())
	}
	msgID := ack.GetAck().GetMessageId()
	echo := b.receive(func(env *rpc.ServerEnvelope) bool {
		msgs := env.GetNewMessages().GetMessages()
		return len(msgs) > 0 && msgs[0].GetSeq() == 2
	}, envelopeTimeout)
	if echo == nil {
		t.Fatal("timed out waiting for bob's poll echo")
	}
	got := echo.GetNewMessages().GetMessages()[0]
	if got.GetKind() != rpc.MessageKind_MESSAGE_KIND_POLL {
		t.Fatalf("bob got kind %s, want MESSAGE_KIND_POLL", got.GetKind())
	}
	base := got.GetContent().GetPoll().GetPoll()
	if base.GetQuestion() != "lunch?" || base.GetAnonymous() {
		t.Fatalf("poll echo content = %+v", base)
	}
	if c := optionIDs(base); c[1] != 0 || c[2] != 0 || len(c) != 2 {
		t.Fatalf("fresh poll counts = %+v", c)
	}

	// Bob votes option 1: counts + total fan out count-only to both sockets.
	vote(b, "poll-v1", chatID, msgID, 1, false)
	for _, c := range []*wsClient{a, b} {
		p := pollSnapshot(t, c, msgID)
		if p.GetTotalVotes() != 1 {
			t.Fatalf("after first vote total = %d, want 1", p.GetTotalVotes())
		}
		if c := optionIDs(p); c[1] != 1 || c[2] != 0 {
			t.Fatalf("after first vote counts = %+v", c)
		}
		assertNoMineOnBroadcast(t, p)
	}

	// Alice votes option 2 → 1/1 on both sockets.
	vote(a, "poll-v2", chatID, msgID, 2, false)
	for _, c := range []*wsClient{a, b} {
		p := pollSnapshot(t, c, msgID)
		if p.GetTotalVotes() != 2 || !(optionIDs(p)[1] == 1 && optionIDs(p)[2] == 1) {
			t.Fatalf("after second vote = total %d counts %+v", p.GetTotalVotes(), optionIDs(p))
		}
		assertNoMineOnBroadcast(t, p)
	}

	// Bob moves 1 → 2 (one vote per user).
	vote(b, "poll-move", chatID, msgID, 2, false)
	for _, c := range []*wsClient{a, b} {
		p := pollSnapshot(t, c, msgID)
		if p.GetTotalVotes() != 2 || !(optionIDs(p)[1] == 0 && optionIDs(p)[2] == 2) {
			t.Fatalf("after move = total %d counts %+v", p.GetTotalVotes(), optionIDs(p))
		}
	}

	// Bob withdraws entirely.
	vote(b, "poll-rm", chatID, msgID, 0, true)
	for _, c := range []*wsClient{a, b} {
		p := pollSnapshot(t, c, msgID)
		if p.GetTotalVotes() != 1 || !(optionIDs(p)[1] == 0 && optionIDs(p)[2] == 1) {
			t.Fatalf("after withdraw = total %d counts %+v", p.GetTotalVotes(), optionIDs(p))
		}
	}

	// Only the creator can close: Bob is forbidden.
	closePoll(b, "poll-close-b", chatID, msgID)
	if errEv := b.expectError(envelopeTimeout); errEv == nil {
		t.Fatal("expected FORBIDDEN for non-creator close")
	}

	// Alice closes, freezing the poll on both sockets.
	closePoll(a, "poll-close-a", chatID, msgID)
	for _, c := range []*wsClient{a, b} {
		p := pollSnapshot(t, c, msgID)
		if !p.GetClosed() {
			t.Fatalf("closed poll reports open: %+v", p)
		}
	}

	// Voting (set and withdraw) after close is invalid input.
	vote(b, "poll-late", chatID, msgID, 1, false)
	if errEv := b.expectError(envelopeTimeout); errEv == nil ||
		errEv.GetCode() != rpc.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("vote after close error = %+v, want invalid argument", errEv)
	}
	vote(b, "poll-late-rm", chatID, msgID, 0, true)
	if errEv := b.expectError(envelopeTimeout); errEv == nil ||
		errEv.GetCode() != rpc.ErrorCode_ERROR_CODE_INVALID_ARGUMENT {
		t.Fatalf("withdraw after close error = %+v, want invalid argument", errEv)
	}

	// A non-member cannot vote at all.
	charlie := s.signUp(t, "poll-charlie-"+uuid.NewString()[:8]+"@bloom.test", "poll-charlie")
	ch := s.dial(t, charlie.AccessToken)
	if ch.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil {
		t.Fatal("charlie hello missing")
	}
	vote(ch, "poll-nope", chatID, msgID, 1, false)
	if errEv := ch.expectError(envelopeTimeout); errEv == nil ||
		errEv.GetCode() != rpc.ErrorCode_ERROR_CODE_FORBIDDEN {
		t.Fatalf("non-member vote error = %+v, want forbidden", errEv)
	}
}

func TestVoiceStickerWireJourney(t *testing.T) {
	s := start(t)

	alice := s.signUp(t, "rich-alice-"+uuid.NewString()[:8]+"@bloom.test", "rich-alice")
	bob := s.signUp(t, "rich-bob-"+uuid.NewString()[:8]+"@bloom.test", "rich-bob")
	carol := s.signUp(t, "rich-carol-"+uuid.NewString()[:8]+"@bloom.test", "rich-carol")
	chatID := s.startDirect(t, alice.AccessToken, bob.User.ID)

	a := s.dial(t, alice.AccessToken)
	b := s.dial(t, bob.AccessToken)
	if a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil ||
		b.receive(func(env *rpc.ServerEnvelope) bool { return env.GetHello() != nil }, envelopeTimeout) == nil {
		t.Fatal("timed out waiting for Hello")
	}

	// Prime the fresh chat channel.
	sendText(a, "rich-prime", chatID, "prime")
	if ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout); ack == nil {
		t.Fatal("prime ack missing")
	}

	// Upload an audio clip (kind=audio) and a sticker image (kind=photo).
	audio := s.uploadForm(t, alice.AccessToken, "clip.webm", "audio/webm", "audio", []byte("voice-clip-bytes"))
	if audio["kind"] != "MEDIA_KIND_AUDIO" {
		t.Fatalf("audio upload kind = %v, want MEDIA_KIND_AUDIO", audio["kind"])
	}
	audioID := audio["id"].(string)
	sticker := s.uploadForm(t, alice.AccessToken, "heart.png", "image/png", "photo", tinyPNG(t))
	stickerID := sticker["id"].(string)

	// Voice message: ack seq 2 + faithful fanout with duration and metadata.
	a.send(&rpc.ClientEnvelope{RequestId: "rich-voice", Msg: &rpc.ClientEnvelope_SendMessage{
		SendMessage: &rpc.SendMessage{
			ConversationId:  chatID,
			ClientMessageId: uuid.NewString(),
			Content: &rpc.MessageContent{
				Type: &rpc.MessageContent_Voice{Voice: &rpc.VoiceContent{
					File:       &rpc.File{Id: audioID},
					DurationMs: 2500,
				}},
			},
		},
	}})
	ack := a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if ack == nil || ack.GetAck().GetSeq() != 2 {
		t.Fatalf("voice send ack = %+v", ack.GetAck())
	}
	echo := b.receive(func(env *rpc.ServerEnvelope) bool {
		msgs := env.GetNewMessages().GetMessages()
		return len(msgs) > 0 && msgs[0].GetSeq() == 2
	}, envelopeTimeout)
	if echo == nil {
		t.Fatal("timed out waiting for bob's voice echo")
	}
	voice := echo.GetNewMessages().GetMessages()[0]
	if voice.GetKind() != rpc.MessageKind_MESSAGE_KIND_VOICE {
		t.Fatalf("bob got kind %s, want MESSAGE_KIND_VOICE", voice.GetKind())
	}
	vc := voice.GetContent().GetVoice()
	if vc.GetFile().GetId() != audioID || vc.GetDurationMs() != 2500 {
		t.Fatalf("voice content mismatch: %+v", vc)
	}

	// Sticker message: ack seq 3 + kind + emoji fanout.
	a.send(&rpc.ClientEnvelope{RequestId: "rich-sticker", Msg: &rpc.ClientEnvelope_SendMessage{
		SendMessage: &rpc.SendMessage{
			ConversationId:  chatID,
			ClientMessageId: uuid.NewString(),
			Content: &rpc.MessageContent{
				Type: &rpc.MessageContent_Sticker{Sticker: &rpc.StickerContent{
					File:  &rpc.File{Id: stickerID},
					Emoji: "😀",
				}},
			},
		},
	}})
	ack = a.receive(func(env *rpc.ServerEnvelope) bool { return env.GetAck() != nil }, envelopeTimeout)
	if ack == nil || ack.GetAck().GetSeq() != 3 {
		t.Fatalf("sticker send ack = %+v", ack.GetAck())
	}
	echo = b.receive(func(env *rpc.ServerEnvelope) bool {
		msgs := env.GetNewMessages().GetMessages()
		return len(msgs) > 0 && msgs[0].GetSeq() == 3
	}, envelopeTimeout)
	if echo == nil {
		t.Fatal("timed out waiting for bob's sticker echo")
	}
	stick := echo.GetNewMessages().GetMessages()[0]
	if stick.GetKind() != rpc.MessageKind_MESSAGE_KIND_STICKER {
		t.Fatalf("bob got kind %s, want MESSAGE_KIND_STICKER", stick.GetKind())
	}
	sc := stick.GetContent().GetSticker()
	if sc.GetFile().GetId() != stickerID || sc.GetEmoji() != "😀" {
		t.Fatalf("sticker content mismatch: %+v", sc)
	}

	// file_accessible download gating: participant streams the audio + sticker
	// image, the outsider is forbidden for both payloads.
	for _, id := range []string{audioID, stickerID} {
		if status, _ := s.downloadBytes(t, bob.AccessToken, id); status != 200 {
			t.Fatalf("participant download %s status = %d, want 200", id, status)
		}
		if status, _ := s.downloadBytes(t, carol.AccessToken, id); status != 403 {
			t.Fatalf("outsider download %s status = %d, want 403", id, status)
		}
	}
}
