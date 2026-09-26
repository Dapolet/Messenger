// Package config loads the Bloom server configuration from the environment.
// Everything is optional-in-development: every key falls back to a sane
// localhost default so that `go run ./cmd/api` works with docker-compose as
// the only prerequisite.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"
)

type SMTP struct {
	Host   string
	Port   int
	From   string
	Enable bool
}

// S3 holds the object-storage settings used for message attachments. Dev
// defaults point at the MinIO service in docker-compose (bucket morse-media).
type S3 struct {
	Endpoint  string // host:port, without scheme
	AccessKey string
	SecretKey string
	Bucket    string
	Region    string
	UseSSL    bool
}

type Config struct {
	AppEnv          string
	HTTPAddr        string
	PublicURL       string
	LogLevel        slog.Level
	DatabaseURL     string
	RedisURL        string
	JWTSecret       []byte
	OTPHMACSecret   []byte
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	SMTP            SMTP
	OTPDevPrint     bool
	// MaxImageBytes / upload limits arrive with media in Phase 2.
	MaxUploadBytes int64
	S3             S3

	VAPIDPublicKey  string
	VAPIDPrivateKey string
	VAPIDSubject    string
}

func Load() (*Config, error) {
	c := &Config{
		AppEnv:          getenv("MOSSE_APP_ENV", "development"),
		HTTPAddr:        getenv("MOSSE_HTTP_ADDR", ":8080"),
		PublicURL:       getenv("MOSSE_PUBLIC_URL", "http://localhost:8080"),
		LogLevel:        parseLogLevel(getenv("MOSSE_LOG_LEVEL", "info")),
		DatabaseURL:     getenv("MOSSE_DATABASE_URL", "postgres://morse:morse@localhost:5432/morse?sslmode=disable"),
		RedisURL:        getenv("MOSSE_REDIS_URL", "redis://localhost:6379/0"),
		JWTSecret:       []byte(getenv("MOSSE_JWT_SECRET", "dev-only-secret-change-me-0123456789abcdef")),
		OTPHMACSecret:   []byte(getenv("MOSSE_OTP_HMAC_SECRET", "dev-only-otp-secret-0123456789abcdef")),
		AccessTokenTTL:  mustDuration(getenv("MOSSE_ACCESS_TOKEN_TTL", "15m")),
		RefreshTokenTTL: mustDuration(getenv("MOSSE_REFRESH_TOKEN_TTL", "8760h")),
		OTPDevPrint:     getenvBool("MOSSE_OTP_DEV_PRINT", true),
		MaxUploadBytes:  mustInt64(getenv("MOSSE_MAX_UPLOAD_BYTES", "26214400")), // 25 MiB
		S3: S3{
			Endpoint:  getenv("MOSSE_S3_ENDPOINT", "localhost:9000"),
			AccessKey: getenv("MOSSE_S3_ACCESS_KEY", "minioadmin"),
			SecretKey: getenv("MOSSE_S3_SECRET_KEY", "minioadmin"),
			Bucket:    getenv("MOSSE_S3_BUCKET", "morse-media"),
			Region:    getenv("MOSSE_S3_REGION", "us-east-1"),
			UseSSL:    getenvBool("MOSSE_S3_USE_SSL", false),
		},
		SMTP: SMTP{
			Host:   getenv("MOSSE_SMTP_HOST", "localhost"),
			Port:   mustInt(getenv("MOSSE_SMTP_PORT", "1025")),
			From:   getenv("MOSSE_SMTP_FROM", "Bloom <noreply@morse.local>"),
			Enable: getenvBool("MOSSE_SMTP_ENABLE", true),
		},
		VAPIDPublicKey:  getenv("MOSSE_VAPID_PUBLIC_KEY", ""),
		VAPIDPrivateKey: getenv("MOSSE_VAPID_PRIVATE_KEY", ""),
		VAPIDSubject:    getenv("MOSSE_VAPID_SUBJECT", "mailto:admin@morse.local"),
	}

	if len(c.JWTSecret) < 16 {
		return nil, fmt.Errorf("config: MOSSE_JWT_SECRET must be at least 16 bytes")
	}
	if len(c.OTPHMACSecret) < 16 {
		return nil, fmt.Errorf("config: MOSSE_OTP_HMAC_SECRET must be at least 16 bytes")
	}
	return c, nil
}

// AfterInit logs the effective non-secret settings for debugging.
func (c *Config) AfterInit() {
	slog.Info("bloom server config",
		"env", c.AppEnv, "http_addr", c.HTTPAddr,
		"access_ttl", c.AccessTokenTTL, "refresh_ttl", c.RefreshTokenTTL,
		"smtp_enabled", c.SMTP.Enable && c.SMTP.Host != "",
		"otp_dev_print", c.OTPDevPrint,
		"s3_endpoint", c.S3.Endpoint, "s3_bucket", c.S3.Bucket,
		"max_upload_bytes", c.MaxUploadBytes,
		"push_enabled", c.VAPIDPrivateKey != "",
	)
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getenvBool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		b, err := strconv.ParseBool(v)
		if err == nil {
			return b
		}
	}
	return def
}

func mustInt(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil {
		return 1025
	}
	return n
}

func mustInt64(v string) int64 {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func mustDuration(v string) time.Duration {
	d, err := time.ParseDuration(v)
	if err != nil {
		return 15 * time.Minute
	}
	return d
}

func parseLogLevel(v string) slog.Level {
	switch v {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
