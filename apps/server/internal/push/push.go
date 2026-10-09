package push

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"bloom/server/internal/audit"
	"bloom/server/internal/config"
	"bloom/server/internal/observability"
	"bloom/server/internal/presence"
	"bloom/server/internal/rpc"
	"bloom/server/internal/store"
)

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
	httpc      *http.Client
	// audit is optional and set after construction.
	audit audit.Recorder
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
		httpc:      newPushClient(),
	}
}

// SetAuditor wires the audit recorder in after construction.
func (s *Service) SetAuditor(a audit.Recorder) { s.audit = a }

func (s *Service) Enabled() bool { return s.enabled }

func (s *Service) PublicKey() string { return s.publicKey }

// Subscribe registers a push endpoint for the user.
//
// The endpoint is the subject, not the user: a browser that can add an endpoint
// can redirect a user's notifications, so "which endpoint started receiving this
// account's messages" is the question worth being able to answer later. The
// endpoint is a bearer-ish URL (the trailing path segment identifies the
// subscription), but it is already stored verbatim in push_subscriptions, so the
// audit row adds no new exposure -- unlike the p256dh and auth secrets, which are
// credentials for that endpoint and are deliberately not recorded.
func (s *Service) Subscribe(ctx context.Context, userID, endpoint, p256dh, auth string) error {
	if err := validateEndpoint(endpoint); err != nil {
		return err
	}
	if err := s.db.UpsertPushSubscription(ctx, userID, endpoint, p256dh, auth); err != nil {
		return err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      userID,
		Action:     audit.ActionPushSubscribe,
		TargetKind: audit.TargetPush,
		TargetID:   endpoint,
	})
	return nil
}

func (s *Service) Unsubscribe(ctx context.Context, userID, endpoint string) error {
	if err := s.db.DeletePushSubscription(ctx, userID, endpoint); err != nil {
		return err
	}
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      userID,
		Action:     audit.ActionPushUnsubscribe,
		TargetKind: audit.TargetPush,
		TargetID:   endpoint,
	})
	return nil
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

	sender, err := s.db.GetUserByID(ctx, senderID)
	if err != nil {
		s.logger.Warn("push: sender lookup failed", "error", err)
		return
	}
	senderName := sender.DisplayName
	if senderName == "" {
		senderName = sender.Username
	}
	now := time.Now()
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
			s.sendToTarget(ctx, t, chatID, msg.GetId(), senderName)
		}(t)
	}
	wg.Wait()
}

// sendToTarget delivers one notification to one subscription.
//
// The payload deliberately carries no message text. The web-push body is
// end-to-end encrypted to the subscription (AES-128-GCM, keyed by the
// subscriber's p256dh/auth), so the push service relays only ciphertext -- but
// the decrypted text is then rendered on the recipient's *lock screen*, where
// anyone holding the phone can read it, and it is readable by any other app
// with notification access. senderName is kept: the recipient has to know who
// messaged them, and the server already learns membership from the roster.
//
// A "show preview" user preference can reintroduce this behind an explicit
// opt-in; until that exists the notification says only that a message arrived.
func (s *Service) sendToTarget(ctx context.Context, t store.PushTarget, chatID, messageID, senderName string) {
	payload, err := json.Marshal(map[string]string{
		"chatId":     chatID,
		"messageId":  messageID,
		"senderName": senderName,
	})
	if err != nil {
		return
	}
	s.sendOne(ctx, t, payload)
}

func (s *Service) sendOne(ctx context.Context, t store.PushTarget, payload []byte) {
	if validateEndpoint(t.Endpoint) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := webpush.SendNotificationWithContext(ctx, payload,
		&webpush.Subscription{
			Endpoint: t.Endpoint,
			Keys:     webpush.Keys{P256dh: t.P256dh, Auth: t.Auth},
		},
		&webpush.Options{
			HTTPClient:      s.httpc,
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
