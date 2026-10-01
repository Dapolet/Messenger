// Command api runs the Bloom chat server (REST + WebSocket gateway).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/redis/go-redis/v9"

	"bloom/server/internal/audit"
	"bloom/server/internal/auth"
	"bloom/server/internal/bots"
	"bloom/server/internal/chats"
	"bloom/server/internal/config"
	"bloom/server/internal/files"
	"bloom/server/internal/folders"
	"bloom/server/internal/gifs"
	"bloom/server/internal/httpserver"
	"bloom/server/internal/messages"
	"bloom/server/internal/observability"
	"bloom/server/internal/presence"
	"bloom/server/internal/push"
	"bloom/server/internal/ratelimit"
	"bloom/server/internal/storage"
	"bloom/server/internal/store"
	"bloom/server/internal/sync"
	"bloom/server/internal/typing"
	"bloom/server/internal/users"
	"bloom/server/internal/wsgateway"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// Log the effective non-secret settings at boot. Without this the only way
	// to confirm a value like the trusted-proxy list or the upload ceiling is to
	// reproduce the environment by hand.
	cfg.AfterInit()
	if cfg.VAPIDPrivateKey == "" && cfg.AppEnv != "production" {
		pub, priv, kerr := webpush.GenerateVAPIDKeys()
		if kerr != nil {
			return kerr
		}
		cfg.VAPIDPublicKey, cfg.VAPIDPrivateKey = pub, priv
	}
	logger := setupLogger(cfg)
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	if err := db.Migrate(ctx); err != nil {
		return err
	}

	redisAddr, err := redisAddr(cfg.RedisURL)
	if err != nil {
		return err
	}
	rdb := redis.NewClient(&redis.Options{Addr: redisAddr})
	if err := rdb.Ping(ctx).Err(); err != nil {
		return err
	}
	defer rdb.Close()

	bucket, err := storage.Open(ctx, cfg.S3)
	if err != nil {
		return err
	}

	metrics := observability.NewMetrics()
	checker := observability.NewChecker(
		func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		func(ctx context.Context) error { return db.Ping(ctx) },
	)

	// The audit service is built before everything that records into it, and
	// handed to each mutating service afterwards. It is the only component both
	// the writers and the admin read endpoint need, which is why it is a single
	// instance rather than one per package.
	auditSvc := audit.New(db, metrics)

	usersSvc := users.New(db)
	presenceSvc := presence.New(rdb)
	typingSvc := typing.New(rdb)
	syncSvc := sync.New(db)
	filesSvc := files.New(db, metrics, bucket, cfg.MaxUploadBytes)
	msgSvc := messages.New(db, metrics, filesSvc)
	chatsSvc := chats.New(db, usersSvc, presenceSvc)
	foldersSvc := folders.New(db)
	pushSvc := push.New(db, presenceSvc, metrics, cfg, logger)
	botSvc := bots.New(db, rdb, metrics)

	authSvc := auth.New(db, rdb, cfg, metrics, usersSvc)

	// The per-user send ceiling. A zero limit is an explicit "disabled" setting,
	// so the limiter is only installed when there is a budget to enforce.
	if cfg.SendLimit > 0 {
		msgSvc.SetSendLimiter(ratelimit.New(rdb, "rl:send:user", cfg.SendLimit, cfg.SendWindow))
	}
	if cfg.UploadLimit > 0 {
		filesSvc.SetUploadLimiter(ratelimit.New(rdb, "rl:upload:user", cfg.UploadLimit, cfg.UploadWindow))
	}

	// Optional collaborators, wired one-directional after construction so the
	// packages stay free of each other. A nil recorder writes no log, which is
	// why this is a setter rather than a constructor argument every caller has
	// to supply.
	authSvc.SetAuditor(auditSvc)
	usersSvc.SetAuditor(auditSvc)
	chatsSvc.SetAuditor(auditSvc)
	msgSvc.SetAuditor(auditSvc)
	pushSvc.SetAuditor(auditSvc)
	botSvc.SetAuditRecorder(auditSvc)

	// The one link that has to be closed after both objects exist. messages needs
	// somewhere to hand a slash command, and bots needs a way to send, so the
	// dependency between the two packages is real but cannot be a constructor
	// argument in either direction without an import cycle. The dispatcher is
	// deliberately a function value rather than the bots service itself, so
	// messages never has to know the bots package exists.
	botSvc.SetSender(msgSvc)
	msgSvc.SetBotDispatcher(botSvc)
	// The dispatch pool drains on shutdown, so a command accepted just before the
	// server stops is still told rather than lost.
	defer botSvc.Stop()

	gateway := wsgateway.New(logger, cfg, rdb, db, metrics, authSvc, chatsSvc, msgSvc, presenceSvc, typingSvc, syncSvc, usersSvc)
	gateway.SetPush(pushSvc)
	// Revocation runs the other way round: the chats service has to be able to
	// reach the gateway so a removed member's sockets stop being entitled the
	// moment their access ends, rather than at the gateway's next reaper sweep.
	chatsSvc.SetRevoker(gateway)
	gateway.Start()
	defer gateway.Stop()

	// The GIF provider is optional, and the way it is optional is by being nil
	// rather than by not registering the route. Leaving Gifs nil is what makes
	// GET /v1/gifs answer 404, which is the only signal the client has to hide
	// the tab. A misconfigured provider name has already failed the boot in
	// config.Load, so reaching here means the feature is simply off.
	var gifProvider gifs.Provider
	if p, err := gifs.New(cfg.GIFProvider, cfg.GIFAPIKey); err == nil {
		gifProvider = p
	} else if !errors.Is(err, gifs.ErrNotConfigured) {
		// Anything other than "not configured" is a mistake that would otherwise
		// show up much later as a tab that quietly never finds anything.
		slog.Warn("gifs: ignoring unusable provider", "err", err)
	}

	handler := httpserver.NewRouter(&httpserver.Deps{
		Config:   cfg,
		DB:       db,
		Metrics:  metrics,
		Checker:  checker,
		Auth:     authSvc,
		Users:    usersSvc,
		Chats:    chatsSvc,
		Messages: msgSvc,
		Files:    filesSvc,
		Folders:  foldersSvc,
		Gateway:  gateway,
		Push:     pushSvc,
		Audit:    auditSvc,
		Bots:     botSvc,
		Gifs:     gifProvider,
	})

	server := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("bloom server listening", "addr", cfg.HTTPAddr, "env", cfg.AppEnv)
		ln, err := net.Listen("tcp", cfg.HTTPAddr)
		if err != nil {
			errCh <- err
			return
		}
		errCh <- server.Serve(ln)
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		slog.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "error", err)
	}
	return nil
}

func redisAddr(redisURL string) (string, error) {
	if !strings.Contains(redisURL, "://") {
		return redisURL, nil
	}
	u, err := url.Parse(redisURL)
	if err != nil {
		return "", fmt.Errorf("config: invalid MOSSE_REDIS_URL: %w", err)
	}
	return u.Host, nil
}

func setupLogger(cfg *config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.AppEnv == "development" {
		return slog.New(slog.NewTextHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, opts))
}
