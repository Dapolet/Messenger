package bots

// Turning events into bot work: the / command fan-out and the button tap.
//
// The two are the same operation with a different source. A command is a text
// message in a conversation a bot is a member of; a callback is a tap by a
// member on a keyboard a bot posted. Both end at Dispatch.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"google.golang.org/protobuf/encoding/protojson"

	"bloom/server/internal/messages"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

// Update kinds. A bot switches on these; the strings are part of the contract
// and are also what the webhook body and the long-poll body carry.
const (
	KindMessage  = "message"
	KindCallback = "callback"
)

// DispatchCommand fans a committed command out to every bot in the conversation.
//
// It satisfies messages.BotDispatcher, which is why the argument type lives in
// messages and this method takes it as its own parameter: messages cannot import
// bots, so the seam is an interface and the concrete type appears on neither side
// of it.
func (s *Service) DispatchCommand(ctx context.Context, cmd messages.BotCommand) error {
	// One query, and the common case is that it is empty. Nothing below runs
	// for a conversation with no bots, which is most of them.
	members, err := s.db.BotMembersInChat(ctx, cmd.ConversationID)
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return nil
	}
	// A message from a bot is not dispatched at all, and the check is free: the
	// sender being in this list is exactly what "the sender is a bot in this
	// conversation" means, so it costs nothing over the query already made.
	//
	// The alternative — only skipping the sender — stops a bot hearing itself but
	// not two bots talking to each other, and that is the worse loop. A bot that
	// replies with a leading slash is relayed to its peers, one of them replies,
	// and the pair generate traffic until a queue overflows. Commands are addressed
	// by people; a bot's own output is not a request, however it happens to be
	// spelled.
	for _, m := range members {
		if m.UserID == cmd.SenderID {
			return nil
		}
	}
	// Resolved only now that there is a bot to tell. On the send path this is
	// the difference between one extra query per message ever and one per
	// message in a conversation that actually has a bot in it.
	sender, _ := s.db.GetUserByID(ctx, cmd.SenderID)

	// The update id is derived from the message, not minted. A redelivery of
	// the same message therefore carries the same id, which is what lets a bot
	// dedupe — and a bot cannot dedupe an id that changes on every attempt.
	u := Update{
		UpdateID:       "msg:" + cmd.MessageID,
		Kind:           KindMessage,
		ConversationID: cmd.ConversationID,
		MessageID:      cmd.MessageID,
		Seq:            cmd.Seq,
		Text:           cmd.Text,
		UserID:         cmd.SenderID,
		SentAt:         s.now().Unix(),
	}
	if sender != nil {
		u.Username = sender.Username
	}
	// Queued rather than delivered here. This is called on the send path, after
	// the message has committed, and a webhook delivery is worth up to
	// webhookTimeout — so doing it inline would make a user's send wait on a bot's
	// server, and would drop the delivery outright if the client hung up first.
	return s.enqueueDispatch(ctx, members, u)
}

// fanOut delivers one update to several bots concurrently and reports the first
// failure.
//
// Concurrent because the deliveries are independent and each is bounded by the
// webhook timeout: serially, a conversation with four slow bots would hold the
// sender's request for four timeouts instead of one. Every bot is still given the
// update — a failure for one does not cancel the rest, because a bot that
// missed a command would never learn it had.
func (s *Service) fanOut(ctx context.Context, members []store.BotMember, u Update) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	for _, m := range members {
		wg.Add(1)
		go func(m store.BotMember) {
			defer wg.Done()
			if err := s.Dispatch(ctx, m, u); err != nil {
				// The update is delivered after the message is committed, so
				// there is no caller to return this to; it is logged and the
				// counter moved by Dispatch.
				slog.Warn("bots: update delivery failed", "bot", m.UserID, "update", u.UpdateID, "err", err)
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		}(m)
	}
	wg.Wait()
	return first
}

// HandleCallbackResult is what a tap produces for the bot.
type HandleCallbackResult struct {
	BotUserID string
	Update    Update
}

// HandleCallback routes a button tap to the bot that posted the button.
//
// It is authorised twice, and the second check is the one that matters. The
// caller must be a member of the conversation, because the tap comes from a
// person and a person who cannot see the chat has no business pressing its
// buttons. And the button must belong to a message a bot actually posted in that
// same conversation, so a caller cannot point the tap at an arbitrary message id
// and have the bot receive a callback_data value they chose.
//
// The bot is resolved from the message's sender, not from the request body: a
// caller-supplied bot id would be a way to route a tap to a bot that did not
// post the button.
func (s *Service) HandleCallback(ctx context.Context, actorID, chatID, messageID, callbackData string) (*HandleCallbackResult, error) {
	if callbackData == "" {
		return nil, fmt.Errorf("%w: callback_data is required", ErrInvalid)
	}
	if len(callbackData) > 64 {
		return nil, fmt.Errorf("%w: callback_data too long", ErrInvalid)
	}
	// The tapper must be in the conversation.
	ok, err := s.db.IsMember(ctx, actorID, chatID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotMember
	}
	msg, err := s.db.MessageByID(ctx, chatID, messageID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	// And the message must be a bot's, in this conversation, carrying a keyboard.
	bot, err := s.db.BotByID(ctx, msg.SenderID)
	if err != nil {
		if errors.Is(err, store.ErrBotNotFound) {
			return nil, fmt.Errorf("%w: that message was not sent by a bot", ErrInvalid)
		}
		return nil, err
	}
	var content rpc.MessageContent
	if err := protojson.Unmarshal(msg.Content, &content); err != nil {
		return nil, err
	}
	kb := content.GetInlineKeyboard()
	if kb == nil {
		return nil, fmt.Errorf("%w: that message has no inline keyboard", ErrInvalid)
	}
	// The data must actually be one of the buttons on that message. Without this
	// the endpoint would accept any string and forward it to the bot, which
	// makes it an oracle the bot has to defend against on its own.
	if !keyboardHasData(kb, callbackData) {
		return nil, fmt.Errorf("%w: callback_data is not a button on that message", ErrInvalid)
	}
	actor, _ := s.db.GetUserByID(ctx, actorID)
	u := Update{
		UpdateID:       "cb:" + messageID + ":" + actorID,
		Kind:           KindCallback,
		ConversationID: chatID,
		MessageID:      messageID,
		Seq:            msg.Seq,
		Text:           actorID,
		CallbackData:   callbackData,
		UserID:         actorID,
		SentAt:         s.now().Unix(),
	}
	if actor != nil {
		u.Username = actor.Username
		u.Text = actor.Username
	}
	// Queued for the same reason a command is: the tap must not wait on a webhook.
	// The response below reports that the tap was accepted, not that the bot has
	// already acted on it, which is the only promise this endpoint can keep.
	if err := s.enqueueDispatch(ctx, []store.BotMember{botMemberFrom(bot)}, u); err != nil {
		return nil, err
	}
	s.RecordCallback(ctx, actorID, chatID, messageID)
	return &HandleCallbackResult{BotUserID: bot.UserID, Update: u}, nil
}

// botMemberFrom adapts a bot to the member shape the dispatcher delivers through.
//
// The webhook url has to be carried across, not just the id. Without it the
// dispatcher sees a bot with no webhook and queues the update for a long-poll that
// may never come, so a bot configured for webhook delivery would silently stop
// receiving callbacks the moment it sent its first inline keyboard — while
// command dispatch, which reads the url from BotMembersInChat, kept working. The
// two paths have to agree on how a bot is reached or a bot author has to debug a
// transport that changes per feature.
func botMemberFrom(b *store.Bot) store.BotMember {
	m := store.BotMember{UserID: b.UserID, WebhookURL: b.WebhookURL}
	m.HasWebhook = m.WebhookURL != nil && *m.WebhookURL != ""
	return m
}

// keyboardHasData reports whether a stored inline keyboard offers this
// callback_data. A bot that legitimately uses the same payload twice is
// answered twice; nothing depends on the tap being unique per button.
func keyboardHasData(kb *rpc.InlineKeyboardContent, data string) bool {
	for _, row := range kb.GetInlineKeyboard() {
		for _, b := range row.GetButtons() {
			if b.GetCallbackData() == data {
				return true
			}
		}
	}
	return false
}
