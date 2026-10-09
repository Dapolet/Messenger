package bots

// Update delivery: the webhook POST and the long-poll queue.
//
// Both are reached from the same Dispatch call, chosen by whether the bot has a
// webhook url. A bot with a url gets the update pushed to it; a bot without one
// gets it queued for GetUpdates. A bot with a url does not also get it queued:
// silently queueing for a bot that will never poll would fill a list to its cap
// and start counting drops against a bot that is not listening.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/redis/go-redis/v9"

	"bloom/server/internal/audit"
	"bloom/server/internal/safehttp"
	"bloom/server/internal/store"
)

// validateWebhookURL rejects a target that would make the server a request
// forwarder into places the caller cannot otherwise reach.
//
// A bot webhook is an outbound HTTP request to a URL an authenticated user
// chose, and the bot's own response body comes back into the server. That is an
// SSRF primitive: file:// and gopher:// read local state through a client that
// would otherwise be denied it, and an http url aimed at a link-local address
// reaches a cloud metadata service and returns credentials to the caller.
//
// The rules themselves live in safehttp, shared with the GIF provider, because
// this is the second feature to need them and a second copy is a second set of
// bugs. Redirects are followed by the shared client, so the check is repeated
// per hop by the transport's own guard below.
func validateWebhookURL(ctx context.Context, raw string) error {
	if err := safehttp.ValidatePublicURL(ctx, raw); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// isPublicIP is the shared check, named locally because the dialer below reads
// better against a package-local name.
func isPublicIP(ip net.IP) bool { return safehttp.IsPublicIP(ip) }

// webhookTransport is the transport every bot webhook is delivered through.
//
// The default transport is unsafe for a caller-supplied url for two reasons that
// both have to be closed here, at the only place the connection is actually made.
//
// The first is that the name is resolved twice. Validating a url and then handing
// the host string to a transport that resolves it again is a check of a different
// lookup than the one the connection uses, so a name whose first answer is public
// and whose second answer is 169.254.169.254 passes validation and connects to
// the metadata service. This dialer resolves once, checks that answer, and dials
// that address.
//
// The second is proxy environment variables. The default transport honours
// HTTPS_PROXY, which would move the connection to a host that no address check
// ever sees, so Proxy is explicitly nil rather than left to the default.
type webhookTransport struct {
	dialer net.Dialer
	// resolve is the name lookup, as a field so a test can make a name answer
	// differently on the second call than on the first. That substitution is the
	// entire rebinding attack, so the defence against it cannot be tested without
	// a way to lie to the resolver.
	resolve func(ctx context.Context, host string) ([]net.IP, error)
}

// DialContext resolves the host, refuses anything non-public, and dials the
// address it just checked.
//
// The url keeps its hostname, so the TLS handshake still sends the original
// server name and still validates the certificate against it: only the route to
// the socket is pinned, not the identity of the peer. That is what lets a
// certificate for "bot.example" be verified while the connection goes to the one
// IP that was approved.
func (t *webhookTransport) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("bots: webhook address %q: %w", addr, err)
	}
	resolve := t.resolve
	if resolve == nil {
		resolve = resolveWebhookHost
	}
	ips, err := resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	// Every answer has to be public, not just the one that gets dialed: a name
	// with one public and one private answer is a name that will fail here or
	// there depending on which the resolver hands back.
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return nil, fmt.Errorf("%w: webhook host resolves to a non-public address", ErrInvalid)
		}
	}
	var lastErr error
	for _, ip := range ips {
		conn, err := t.dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("bots: webhook dial: %w", lastErr)
}

// resolveWebhookHost returns the addresses a webhook host may be reached at,
// treating an IP literal as its own single answer.
func resolveWebhookHost(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("%w: webhook host does not resolve", ErrInvalid)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%w: webhook host does not resolve", ErrInvalid)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

// newWebhookClient builds the client used for delivery.
//
// Redirects are refused rather than followed. A redirect target is a second url
// that nobody validated, and a public host that answers 302 to an internal one is
// the cheapest possible way around a url check, so the rule is that a webhook
// endpoint has to be the endpoint: no hop, no ambiguity about which host the
// update reached.
func newWebhookClient() *http.Client {
	return &http.Client{
		Timeout: webhookTimeout,
		Transport: &http.Transport{
			// Proxy is nil rather than ProxyFromEnvironment: a proxy moves the
			// connection to a host that no address check ever sees, which undoes
			// the pinning below. A deployment that needs an egress proxy has to
			// say so here, where the tradeoff is visible, rather than inherit it
			// from an environment variable.
			Proxy: nil,
			DialContext: (&webhookTransport{
				dialer: net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second},
			}).DialContext,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout: 5 * time.Second,
			// A custom dialer opts out of the automatic HTTP/2 upgrade. That is
			// deliberate rather than incidental: h2 negotiates over the connection
			// this dialer just pinned, and one connection with one checked address
			// is easier to reason about than a multiplexed one.
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          16,
			IdleConnTimeout:       30 * time.Second,
			ExpectContinueTimeout: time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return fmt.Errorf("%w: webhook refused a redirect", ErrInvalid)
		},
	}
}

// Dispatch delivers an update to a bot, by webhook or by queue.
//
// It is called after the triggering message is committed, so a failure here
// cannot fail a user's send. The error is returned for the caller to log and
// count, never to propagate into the request path.
func (s *Service) Dispatch(ctx context.Context, bot store.BotMember, u Update) error {
	if u.UpdateID == "" {
		// A bot cannot dedupe what it cannot name, and an unnamed update makes
		// at-least-once delivery indistinguishable from a flood.
		return fmt.Errorf("%w: update_id is required", ErrInvalid)
	}
	if u.SentAt == 0 {
		u.SentAt = s.now().Unix()
	}
	if bot.HasWebhook {
		return s.postWebhook(ctx, bot, u)
	}
	return s.enqueue(ctx, bot.UserID, u)
}

// enqueue appends an update to a bot's queue, dropping the oldest beyond the
// depth cap and counting what was lost.
func (s *Service) enqueue(ctx context.Context, botUserID string, u Update) error {
	body, err := json.Marshal(u)
	if err != nil {
		return err
	}
	key := queueKey(botUserID)
	// One pipeline for the whole read-modify-write. LTrim returns a string, not
	// a count, so the drop count has to come from the length delta -- and taking
	// the length outside the pipeline would let two concurrent enqueues both
	// read the same "before" and each believe it dropped the other's entry.
	//
	// RPUSH to the tail and LTRIM from the head means the *oldest* is what falls
	// off, which is what a bot working through a backlog wants.
	pipe := s.rdb.Pipeline()
	before := pipe.LLen(ctx, key)
	pipe.RPush(ctx, key, body)
	pipe.LTrim(ctx, key, -queueDepth, -1)
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	n, err := before.Result()
	if err != nil {
		return err
	}
	if dropped := n + 1 - queueDepth; dropped > 0 && s.metrics != nil {
		s.metrics.BotUpdatesDropped.Add(float64(dropped))
	}
	return nil
}

// postWebhook delivers an update to a bot's registered url.
//
// A non-2xx is an error rather than a warning: the bot did not get the update,
// and this is the only place that will ever know. The bot is not queued as a
// fallback, because a bot that has a webhook url is expected to own its own
// retry, and a silent double-delivery path is worse than a visible failure.
func (s *Service) postWebhook(ctx context.Context, bot store.BotMember, u Update) error {
	if bot.WebhookURL == nil || *bot.WebhookURL == "" {
		return fmt.Errorf("%w: bot has no webhook url", ErrInvalid)
	}
	body, err := json.Marshal(u)
	if err != nil {
		return err
	}
	// One budget covers validation and delivery together, so a name that takes
	// five seconds to resolve eats into the same five seconds the bot is allowed
	// rather than getting five more.
	reqCtx, cancel := context.WithTimeout(ctx, webhookTimeout)
	defer cancel()
	// Re-validated on the way out as well as on the way in. The stored url was
	// checked at set time, but a row edited directly, or a check written before
	// this rule existed, must not become a standing SSRF primitive. This is the
	// early, friendly check; webhookTransport.DialContext is what actually
	// enforces it, since only it knows which address the socket went to.
	if err := validateWebhookURL(reqCtx, *bot.WebhookURL); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, *bot.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Bloom-Bot/1")
	// The bot is identified by the target path it configured, not by a header
	// it can be tricked into echoing.
	req.Header.Set("X-Bloom-Bot-Id", bot.UserID)

	resp, err := s.httpc.Do(req)
	if err != nil {
		if s.metrics != nil {
			s.metrics.BotWebhookFailures.Inc()
			s.metrics.BotCommandsDispatched.WithLabelValues("webhook").Inc()
		}
		return fmt.Errorf("bots: webhook delivery: %w", err)
	}
	defer resp.Body.Close()
	// Drain a bounded amount so the connection can be reused. A bot that returns
	// a huge body is not going to be paged out of, but an unread body holds a
	// connection until the transport gives up.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if s.metrics != nil {
		s.metrics.BotCommandsDispatched.WithLabelValues("webhook").Inc()
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if s.metrics != nil {
			s.metrics.BotWebhookFailures.Inc()
		}
		return fmt.Errorf("bots: webhook returned %d", resp.StatusCode)
	}
	return nil
}

// WebhookSecretPathFor is a small helper for the handler and for tests that need
// to build the ingress path a bot is expected to receive.
func WebhookSecretPathFor(botUserID, secret string) string {
	return "/v1/bots/" + botUserID + "/webhook/" + url.PathEscape(secret)
}

// GetUpdates is the long-poll. It returns as soon as an update is available, or
// after timeout with an empty slice.
//
// BRPOP with a zero timeout would block forever, which is a way to hold a
// connection and a goroutine indefinitely, so the timeout is clamped.
func (s *Service) GetUpdates(ctx context.Context, botUserID string, timeout time.Duration) ([]Update, error) {
	if timeout <= 0 {
		timeout = defaultLongPoll
	}
	if timeout > maxLongPoll {
		timeout = maxLongPoll
	}
	// Redis treats a non-positive timeout as "block forever", which is a way to
	// pin a connection and a goroutine for good; the clamps above guarantee at
	// least a second.
	if timeout < time.Second {
		timeout = time.Second
	}
	res, err := s.rdb.BRPop(ctx, timeout, queueKey(botUserID)).Result()
	if err != nil {
		if err == redis.Nil {
			// The poll expired with nothing queued. An empty result, not an
			// error: the bot should re-poll.
			return []Update{}, nil
		}
		return nil, err
	}
	var u Update
	if err := json.Unmarshal([]byte(res[1]), &u); err != nil {
		// One unparseable entry must not wedge the bot's queue. Drop it and
		// report nothing rather than returning an error that a polling client
		// would treat as fatal and stop polling over.
		return []Update{}, nil
	}
	if s.metrics != nil {
		s.metrics.BotCommandsDispatched.WithLabelValues("longpoll").Inc()
	}
	return []Update{u}, nil
}

// RecordCallback notes a button tap. Kept here so the audit write sits with the
// other bot events rather than in the handler.
func (s *Service) RecordCallback(ctx context.Context, actorID, chatID, messageID string) {
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      actorID,
		Action:     audit.ActionBotCallback,
		TargetKind: audit.TargetMessage,
		TargetID:   messageID,
		Detail:     map[string]any{"conversation_id": chatID},
	})
}

// RecordWebhookIngress notes a webhook delivery attempt. The secret in the path
// is not recorded and never was: it is a credential, and the audit log is not
// the place credentials go.
func (s *Service) RecordWebhookIngress(ctx context.Context, botUserID string) {
	audit.Record(ctx, s.audit, audit.Entry{
		Actor:      botUserID,
		Action:     audit.ActionBotWebhookCall,
		TargetKind: audit.TargetBot,
		TargetID:   botUserID,
	})
}
