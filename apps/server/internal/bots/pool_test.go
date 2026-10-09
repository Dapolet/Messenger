package bots

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"bloom/server/internal/store"
)

// TestEnqueueDispatchDropsWhenTheQueueIsFull pins the overload behaviour.
//
// The pool is fixed, so the only question its capacity raises is what happens when
// it is exceeded. The answer has to be a counted drop rather than a block:
// blocking here would put the queue back on the user's send path, which is the
// exact thing the pool exists to keep it off.
func TestEnqueueDispatchDropsWhenTheQueueIsFull(t *testing.T) {
	// A service with no workers draining it, so the channel fills and stays full.
	s := &Service{dispatchCh: make(chan dispatchJob, 2)}

	for i := 0; i < 2; i++ {
		if err := s.enqueueDispatch(context.Background(), nil, Update{UpdateID: "msg:1"}); err != nil {
			t.Fatalf("job %d rejected while the queue had room: %v", i, err)
		}
	}
	if err := s.enqueueDispatch(context.Background(), nil, Update{UpdateID: "msg:1"}); err == nil {
		t.Fatal("job accepted past the queue depth, want a drop")
	}
}

// TestStopRunsEveryAcceptedJob covers the promise the pool makes: an accepted job
// is actually run, and Stop does not return until it has.
//
// Each job is given an update with no id, which Dispatch rejects before it looks
// at a url or a queue. That failure is the observable signal, and it needs no
// database, no redis, and no listener — which matters, because the pool's
// correctness should not be verifiable only when a network is standing by.
func TestStopRunsEveryAcceptedJob(t *testing.T) {
	logs := captureLogs(t)

	s := &Service{dispatchCh: make(chan dispatchJob, dispatchQueue), now: time.Now}
	s.wg.Add(dispatchWorkers)
	for i := 0; i < dispatchWorkers; i++ {
		go s.dispatchWorker()
	}

	const jobs = 5
	for i := 0; i < jobs; i++ {
		// A member with no webhook and no redis: the id check comes first, so
		// this fails without reaching either.
		if err := s.enqueueDispatch(context.Background(),
			[]store.BotMember{{UserID: "bot-1"}}, Update{}); err != nil {
			t.Fatalf("job %d rejected: %v", i, err)
		}
	}

	s.Stop()

	if got := strings.Count(logs.String(), "update delivery failed"); got != jobs {
		t.Fatalf("delivery attempts = %d, want %d; the pool did not run every accepted job\nlogs:\n%s", got, jobs, logs.String())
	}
}

// TestDeliveryRevalidatesTheWebhookURL proves the check is on the delivery path
// and not only at configuration time.
//
// A bot whose url passed validation when it was set, and whose row was later
// edited to point somewhere internal, must not become a standing SSRF primitive.
// The client here is deliberately permissive — it would happily dial the loopback
// address — so the only thing standing between the request and 127.0.0.1 is the
// revalidation in postWebhook.
func TestDeliveryRevalidatesTheWebhookURL(t *testing.T) {
	captureLogs(t)
	s := &Service{
		httpc: &http.Client{Timeout: time.Second}, // would dial anything
		now:   time.Now,
	}
	target := "http://169.254.169.254/latest/meta-data/"
	err := s.Dispatch(context.Background(),
		store.BotMember{UserID: "bot-1", WebhookURL: &target, HasWebhook: true},
		Update{UpdateID: "msg:1"})
	if err == nil {
		t.Fatal("delivery to a link-local address succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "non-public") && !strings.Contains(err.Error(), "https") {
		t.Errorf("err = %v, want a validation refusal", err)
	}
}

// captureLogs redirects slog for the duration of a test and returns the buffer.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}
