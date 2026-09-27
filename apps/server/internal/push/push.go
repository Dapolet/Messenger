package push

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"bloom/server/internal/config"
	"bloom/server/internal/observability"
	"bloom/server/internal/presence"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

const previewMax = 120

const (
	// fanoutCap bounds one notification's recipient set. Beyond it the least
	// engaged members are dropped and counted; they recover the message via
	// the realtime/sync path on their next connection.
	fanoutCap = 5000
	// fanoutConcurrency bounds simultaneous in-flight webpush HTTP requests so
	// a large chat cannot open thousands of sockets or exhaust the transport's
	// idle pool.
	fanoutConcurrency = 16
)

type Service struct {
	db         *store.DB
	presence   *presence.Service
	metrics    *observability.Metrics
	logger     *slog.Logger
	publicKey  string
	privateKey string
	subject    string
	enabled    bool
}

func New(db *store.DB, presenceSvc *presence.Service, metrics *observability.Metrics, cfg *config.Config, logger *slog.Logger) *Service {
	enabled := cfg.VAPIDPublicKey != "" && cfg.VAPIDPrivateKey != ""
	return &Service{
		db:         db,
		presence:   presenceSvc,
		metrics:    metrics,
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

// NotifyChatMessage fans a chat message out to the push subscriptions of its
// members, skipping the sender, anyone muted, anyone who disabled channel
// notifications, and anyone already online on a socket.
//
// At group scale this is the hottest non-realtime path in the system, so it is
// bounded in three ways: the target query walks subscriptions rather than
// members, presence is resolved for the whole batch in one Redis round trip,
// and delivery runs on a fixed-size worker pool. Beyond fanoutCap the least
// engaged members are dropped and the truncation is counted; those users still
// receive the message when they next connect and pull /difference, so a cap is
// a latency trade rather than a correctness one.
func (s *Service) NotifyChatMessage(ctx context.Context, chatID, senderID string, msg *rpc.Message) {
	if !s.enabled || msg == nil {
		return
	}
	// One extra row is fetched so an overflowing chat is detected without a
	// separate COUNT query.
	targets, err := s.db.PushTargetsForChat(ctx, chatID, senderID, fanoutCap+1)
	if err != nil {
		s.logger.Warn("push: resolve targets failed", "chat", chatID, "error", err)
		return
	}
	if len(targets) == 0 {
		return
	}
	truncated := len(targets) > fanoutCap
	if truncated {
		targets = targets[:fanoutCap]
		s.logger.Warn("push: fanout truncated",
			"chat", chatID, "cap", fanoutCap, "note", "remaining recipients recover via /difference on reconnect")
		s.metrics.PushTruncated.Inc()
	}

	ids := make([]string, 0, len(targets))
	for _, t := range targets {
		ids = append(ids, t.UserID)
	}
	online, err := s.presence.OnlineSet(ctx, ids)
	if err != nil {
		// Failing open would notify every member of a large chat; failing
		// closed would silently drop the notification. Neither is acceptable,
		// so this is logged loudly and delivery is skipped — the recipient
		// still recovers the message through the realtime/sync path.
		s.logger.Error("push: batch presence lookup failed",
			"chat", chatID, "targets", len(targets), "error", err)
		return
	}

	now := time.Now()
	preview := messagePreview(msg)
	sem := make(chan struct{}, fanoutConcurrency)
	var wg sync.WaitGroup
	for _, t := range targets {
		if t.MutedUntil != nil && t.MutedUntil.After(now) {
			continue
		}
		if t.NotifyDisabled {
			continue
		}
		if _, isOnline := online[t.UserID]; isOnline {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(t store.PushTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			s.sendToTarget(ctx, t, chatID, msg.GetId(), preview)
		}(t)
	}
	wg.Wait()
}

// sendToTarget delivers one notification to one subscription.
func (s *Service) sendToTarget(ctx context.Context, t store.PushTarget, chatID, messageID, preview string) {
	payload, err := json.Marshal(map[string]string{
		"chatId":     chatID,
		"messageId":  messageID,
		"senderName": t.DisplayName,
		"preview":    preview,
	})
	if err != nil {
		return
	}
	s.sendOne(ctx, t, payload)
}

func (s *Service) sendOne(ctx context.Context, t store.PushTarget, payload []byte) {
	resp, err := webpush.SendNotificationWithContext(ctx, payload,
		&webpush.Subscription{
			Endpoint: t.Endpoint,
			Keys:     webpush.Keys{P256dh: t.P256dh, Auth: t.Auth},
		},
		&webpush.Options{
			VAPIDPublicKey:  s.publicKey,
			VAPIDPrivateKey: s.privateKey,
			Subscriber:      s.subject,
			TTL:             300,
			Urgency:         webpush.UrgencyNormal,
		})
	if err != nil {
		s.logger.Warn("push: send failed", "user", t.UserID, "error", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		if err := s.db.DeletePushSubscription(ctx, t.UserID, t.Endpoint); err != nil {
			s.logger.Warn("push: prune dead subscription failed", "user", t.UserID, "error", err)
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
