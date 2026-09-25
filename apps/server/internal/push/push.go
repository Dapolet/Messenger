package push

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"morse/server/internal/config"
	"morse/server/internal/presence"
	"morse/server/internal/rpc"
	"morse/server/internal/store"
)

const previewMax = 120

type Service struct {
	db         *store.DB
	presence   *presence.Service
	logger     *slog.Logger
	publicKey  string
	privateKey string
	subject    string
	enabled    bool
}

func New(db *store.DB, presenceSvc *presence.Service, cfg *config.Config, logger *slog.Logger) *Service {
	enabled := cfg.VAPIDPublicKey != "" && cfg.VAPIDPrivateKey != ""
	return &Service{
		db:         db,
		presence:   presenceSvc,
		logger:     logger,
		publicKey:  cfg.VAPIDPublicKey,
		privateKey: cfg.VAPIDPrivateKey,
		subject:    cfg.VAPIDSubject,
		enabled:    enabled,
	}
}

func (s *Service) Enabled() bool { return s.enabled }

func (s *Service) PublicKey() string { return s.publicKey }

func (s *Service) Subscribe(ctx context.Context, userID, endpoint, p256dh, auth string) error {
	return s.db.UpsertPushSubscription(ctx, userID, endpoint, p256dh, auth)
}

func (s *Service) Unsubscribe(ctx context.Context, userID, endpoint string) error {
	return s.db.DeletePushSubscription(ctx, userID, endpoint)
}

func (s *Service) NotifyChatMessage(ctx context.Context, chatID, senderID string, msg *rpc.Message) {
	if !s.enabled || msg == nil {
		return
	}
	targets, err := s.db.PushTargetsForChat(ctx, chatID, senderID)
	if err != nil {
		s.logger.Warn("push: resolve targets failed", "chat", chatID, "error", err)
		return
	}
	now := time.Now()
	preview := messagePreview(msg)
	for _, t := range targets {
		if t.MutedUntil != nil && t.MutedUntil.After(now) {
			continue
		}
		if st, err := s.presence.Get(ctx, t.UserID); err == nil && st.Online {
			continue
		}
		s.sendToUser(ctx, t.UserID, t.DisplayName, chatID, msg.GetId(), preview)
	}
}

func (s *Service) sendToUser(ctx context.Context, userID, senderName, chatID, messageID, preview string) {
	subs, err := s.db.PushSubscriptionsForUser(ctx, userID)
	if err != nil {
		s.logger.Warn("push: load subscriptions failed", "user", userID, "error", err)
		return
	}
	if len(subs) == 0 {
		return
	}
	payload, err := json.Marshal(map[string]string{
		"chatId":     chatID,
		"messageId":  messageID,
		"senderName": senderName,
		"preview":    preview,
	})
	if err != nil {
		return
	}
	for _, sub := range subs {
		s.sendOne(ctx, userID, sub, payload)
	}
}

func (s *Service) sendOne(ctx context.Context, userID string, sub store.PushSubscription, payload []byte) {
	resp, err := webpush.SendNotificationWithContext(ctx, payload,
		&webpush.Subscription{
			Endpoint: sub.Endpoint,
			Keys:     webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth},
		},
		&webpush.Options{
			VAPIDPublicKey:  s.publicKey,
			VAPIDPrivateKey: s.privateKey,
			Subscriber:      s.subject,
			TTL:             300,
			Urgency:         webpush.UrgencyNormal,
		})
	if err != nil {
		s.logger.Warn("push: send failed", "user", userID, "error", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		if err := s.db.DeletePushSubscription(ctx, userID, sub.Endpoint); err != nil {
			s.logger.Warn("push: prune dead subscription failed", "user", userID, "error", err)
		}
	}
}

func messagePreview(msg *rpc.Message) string {
	if msg.GetKind() != rpc.MessageKind_MESSAGE_KIND_TEXT {
		return ""
	}
	text := msg.GetContent().GetText().GetText()
	text = strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	if len([]rune(text)) > previewMax {
		return string([]rune(text)[:previewMax]) + "…"
	}
	return text
}
