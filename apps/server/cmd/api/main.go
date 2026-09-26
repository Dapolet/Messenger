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

	"morse/server/internal/auth"
	"morse/server/internal/chats"
	"morse/server/internal/config"
	"morse/server/internal/files"
	"morse/server/internal/folders"
	"morse/server/internal/httpserver"
	"morse/server/internal/messages"
	"morse/server/internal/observability"
	"morse/server/internal/presence"
	"morse/server/internal/push"
	"morse/server/internal/storage"
	"morse/server/internal/store"
	"morse/server/internal/sync"
	"morse/server/internal/typing"
	"morse/server/internal/users"
	"morse/server/internal/wsgateway"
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

	usersSvc := users.New(db)
	presenceSvc := presence.New(rdb)
	typingSvc := typing.New(rdb)
	syncSvc := sync.New(db)
	filesSvc := files.New(db, bucket, cfg.MaxUploadBytes)
	msgSvc := messages.New(db, metrics, filesSvc)
	chatsSvc := chats.New(db, usersSvc, presenceSvc)
	foldersSvc := folders.New(db)
	pushSvc := push.New(db, presenceSvc, metrics, cfg, logger)

	authSvc := auth.New(db, rdb, cfg, metrics, usersSvc)

	gateway := wsgateway.New(logger, rdb, db, metrics, authSvc, chatsSvc, msgSvc, presenceSvc, typingSvc, syncSvc, usersSvc)
	gateway.SetPush(pushSvc)
	gateway.Start()
	defer gateway.Stop()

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
