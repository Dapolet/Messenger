// Package config loads the Bloom server configuration from the environment.
// Everything is optional-in-development: every key falls back to a sane
// localhost default so that `go run ./cmd/api` works with docker-compose as
// the only prerequisite.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

type SMTP struct {
	Host   string
	Port   int
	From   string
	Enable bool
}

// S3 holds the object-storage settings used for message attachments. Dev
// defaults point at the MinIO service in docker-compose (bucket bloom-media).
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
	// RefreshReuseWindow is how long a refresh-token verifier displaced by
	// rotation stays spendable, so two tabs sharing one device's session row do
	// not sign each other out when they race a refresh. Larger windows are more
	// forgiving to concurrency and lengthen a stolen token's exposure.
	RefreshReuseWindow time.Duration
	SMTP            SMTP
	OTPDevPrint     bool
	// CORSOrigins is the exact list of approved browser origins. Empty is
	// fail-safe in production (Load rejects it) and permissive in development
	// so a bare `go run ./cmd/api` against the compose stack "just works".
	CORSOrigins []string
	// MaxImageBytes / upload limits arrive with media in Phase 2.
	MaxUploadBytes int64
	S3             S3

	VAPIDPublicKey  string
	VAPIDPrivateKey string
	VAPIDSubject    string

	// TrustedProxies are the peers whose X-Forwarded-For header may be believed.
	// Empty means trust nothing, which is the fail-closed default: a header from
	// an untrusted peer is ignored and the connection's own address is used.
	//
	// This gates the identity every auth rate limit is keyed on, so an untrusted
	// header is not a cosmetic problem -- it lets a caller mint unlimited
	// identities and walk past the OTP ceilings.
	TrustedProxies []netip.Prefix

	// WSHandshakeLimit is the max websocket upgrade attempts per minute per
	// client address. It throttles token-guessing and connection churn on the
	// realtime endpoint without touching the REST budget. Generous by default
	// because many users legitimately share one NAT address (a school or office
	// behind a single egress IP), and the reconnection backoff tops out around
	// 60 attempts a minute even in a flapping loop.
	WSHandshakeLimit int
}

// Dev defaults. Named constants so Load() and validateProduction() share one
// truth for "did the operator leave the placeholder".
const (
	devJWTSecret   = "dev-only-secret-change-me-0123456789abcdef"
	devOTPSecret   = "dev-only-otp-secret-0123456789abcdef"
	devDatabaseURL = "postgres://bloom:bloom@localhost:5432/bloom?sslmode=disable"
)

func Load() (*Config, error) {
	var l loader
	c := &Config{
		AppEnv:          getenv("BLOOM_APP_ENV", "development"),
		HTTPAddr:        getenv("BLOOM_HTTP_ADDR", "0.0.0.0:8080"),
		PublicURL:       getenv("BLOOM_PUBLIC_URL", "http://localhost:8080"),
		LogLevel:        parseLogLevel(getenv("BLOOM_LOG_LEVEL", "info")),
		DatabaseURL:     getenv("BLOOM_DATABASE_URL", devDatabaseURL),
		RedisURL:        getenv("BLOOM_REDIS_URL", "redis://localhost:6379/0"),
		JWTSecret:       []byte(getenv("BLOOM_JWT_SECRET", devJWTSecret)),
		OTPHMACSecret:   []byte(getenv("BLOOM_OTP_HMAC_SECRET", devOTPSecret)),
		AccessTokenTTL:  l.duration("BLOOM_ACCESS_TOKEN_TTL", 15*time.Minute),
		RefreshTokenTTL: l.duration("BLOOM_REFRESH_TOKEN_TTL", 365*24*time.Hour),
		RefreshReuseWindow: l.duration("BLOOM_REFRESH_TOKEN_REUSE_WINDOW", 30*time.Second),
		OTPDevPrint:     l.boolean("BLOOM_OTP_DEV_PRINT", true),
		CORSOrigins:     l.list("BLOOM_CORS_ORIGINS"),
		MaxUploadBytes:  l.int64Val("BLOOM_MAX_UPLOAD_BYTES", 25<<20), // 25 MiB
		TrustedProxies:  l.proxies("BLOOM_TRUSTED_PROXIES"),
		WSHandshakeLimit: l.intVal("BLOOM_WS_HANDSHAKE_LIMIT", 300),
		S3: S3{
			Endpoint:  getenv("BLOOM_S3_ENDPOINT", "localhost:9000"),
			AccessKey: getenv("BLOOM_S3_ACCESS_KEY", "minioadmin"),
			SecretKey: getenv("BLOOM_S3_SECRET_KEY", "minioadmin"),
			Bucket:    getenv("BLOOM_S3_BUCKET", "bloom-media"),
			Region:    getenv("BLOOM_S3_REGION", "us-east-1"),
			UseSSL:    l.boolean("BLOOM_S3_USE_SSL", false),
		},
		SMTP: SMTP{
			Host:   getenv("BLOOM_SMTP_HOST", "localhost"),
			Port:   l.intVal("BLOOM_SMTP_PORT", 1025),
			From:   getenv("BLOOM_SMTP_FROM", "Bloom <noreply@bloom.local>"),
			Enable: l.boolean("BLOOM_SMTP_ENABLE", true),
		},
		VAPIDPublicKey:  getenv("BLOOM_VAPID_PUBLIC_KEY", ""),
		VAPIDPrivateKey: getenv("BLOOM_VAPID_PRIVATE_KEY", ""),
		VAPIDSubject:    getenv("BLOOM_VAPID_SUBJECT", "mailto:admin@bloom.local"),
	}

	if len(c.JWTSecret) < 16 {
		l.errs = append(l.errs, fmt.Errorf("BLOOM_JWT_SECRET must be at least 16 bytes"))
	}
	if len(c.OTPHMACSecret) < 16 {
		l.errs = append(l.errs, fmt.Errorf("BLOOM_OTP_HMAC_SECRET must be at least 16 bytes"))
	}
	c.validateProduction(&l)
	if len(l.errs) > 0 {
		// Report every problem at once: an operator fixing a misconfigured
		// deployment should not have to restart once per typo.
		return nil, fmt.Errorf("config: %w", errors.Join(l.errs...))
	}
	return c, nil
}

// validateProduction turns BLOOM_APP_ENV=production into a fail-closed boot:
// the server refuses to start with any dev default that would hand an attacker
// the keys to the account store. The defaults are convenient for `go run`, so
// they must be unusable exactly when the switch to production is declared.
func (c *Config) validateProduction(l *loader) {
	if c.AppEnv != "production" {
		return
	}
	if string(c.JWTSecret) == devJWTSecret {
		l.fail("BLOOM_JWT_SECRET must not be the default development value in production")
	}
	if string(c.OTPHMACSecret) == devOTPSecret {
		l.fail("BLOOM_OTP_HMAC_SECRET must not be the default development value in production")
	}
	if c.DatabaseURL == devDatabaseURL || strings.Contains(c.DatabaseURL, "bloom:bloom@") {
		l.fail("BLOOM_DATABASE_URL must not use the default development credentials in production")
	}
	if c.S3.AccessKey == "minioadmin" && c.S3.SecretKey == "minioadmin" {
		l.fail("BLOOM_S3_ACCESS_KEY / BLOOM_S3_SECRET_KEY must not be the default development credentials in production")
	}
	if c.OTPDevPrint {
		// Phone codes were never a problem here -- email codes are. Dev print
		// puts codes on the log stream, and in production that is an account
		// takeover for anyone who can read logs.
		l.fail("BLOOM_OTP_DEV_PRINT must be false in production")
	}
	if len(c.CORSOrigins) == 0 {
		// A production boot must name its browser origins explicitly; without
		// the allowlist the server either reflects any origin or refuses
		// everything, and neither is a safe default for a credentials-bearing
		// session cookie.
		l.fail("BLOOM_CORS_ORIGINS must list the exact client origins in production")
	}
}

// AfterInit logs the effective non-secret settings for debugging.
// It is called once from cmd/api at boot, before the server starts listening.
func (c *Config) AfterInit() {
	slog.Info("bloom server config",
		"env", c.AppEnv, "http_addr", c.HTTPAddr,
		"access_ttl", c.AccessTokenTTL, "refresh_ttl", c.RefreshTokenTTL,
		"refresh_reuse_window", c.RefreshReuseWindow,
		"smtp_enabled", c.SMTP.Enable && c.SMTP.Host != "",
		"otp_dev_print", c.OTPDevPrint,
		"s3_endpoint", c.S3.Endpoint, "s3_bucket", c.S3.Bucket,
		"max_upload_bytes", c.MaxUploadBytes,
		"push_enabled", c.VAPIDPrivateKey != "",
		// Named explicitly because the empty list is the fail-closed default
		// and "trusts nothing" is a decision an operator needs to see.
		"trusted_proxies", c.TrustedProxies,
	)
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// loader reads typed environment values, recording a descriptive error for each
// one that is set but unparseable.
//
// The previous helpers fell back to a fixed value on a parse error, which turned
// a typo into a silent misconfiguration. mustDuration returned 15m regardless of
// the caller's default, so a malformed BLOOM_REFRESH_TOKEN_TTL silently cut
// refresh tokens from a year to a quarter of an hour; mustInt64 returned 0, so a
// malformed BLOOM_MAX_UPLOAD_BYTES rejected every upload. Neither said anything.
// A value the operator explicitly set must either be understood or stop startup.
type loader struct{ errs []error }

func (l *loader) fail(format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf(format, args...))
}

func (l *loader) boolean(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.fail("%s=%q is not a boolean", key, v)
		return def
	}
	return b
}

func (l *loader) intVal(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		l.fail("%s=%q is not an integer", key, v)
		return def
	}
	if n < 0 {
		l.fail("%s=%q must not be negative", key, v)
		return def
	}
	return n
}

func (l *loader) int64Val(key string, def int64) int64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		l.fail("%s=%q is not an integer", key, v)
		return def
	}
	if n < 0 {
		l.fail("%s=%q must not be negative", key, v)
		return def
	}
	return n
}

func (l *loader) duration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		l.fail("%s=%q is not a duration (try 15m, 24h, 8760h)", key, v)
		return def
	}
	if d <= 0 {
		l.fail("%s=%q must be positive", key, v)
		return def
	}
	return d
}

func (l *loader) list(key string) []string {
	v := os.Getenv(key)
	if strings.TrimSpace(v) == "" {
		return nil
	}
	var out []string
	for _, field := range strings.Split(v, ",") {
		if field = strings.TrimSpace(field); field != "" {
			out = append(out, field)
		}
	}
	return out
}

// proxies parses BLOOM_TRUSTED_PROXIES, a comma-separated list of bare IPs and
// CIDR blocks.
func (l *loader) proxies(key string) []netip.Prefix {
	v := os.Getenv(key)
	if strings.TrimSpace(v) == "" {
		return nil
	}
	var out []netip.Prefix
	for _, field := range strings.Split(v, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		if p, err := netip.ParsePrefix(field); err == nil {
			out = append(out, p)
			continue
		}
		// A bare address is a single-host prefix, so "10.0.0.1" and
		// "10.0.0.1/32" mean the same thing to an operator.
		if addr, err := netip.ParseAddr(field); err == nil {
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		l.fail("%s entry %q is not an IP address or CIDR block", key, field)
	}
	return out
}

// TrustsProxy reports whether addr falls inside one of the configured proxy
// prefixes, i.e. whether X-Forwarded-For may be believed from that peer.
func (c *Config) TrustsProxy(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	// Compare without the zone: a link-local peer arrives with a scope and would
	// otherwise miss an otherwise-matching prefix.
	addr = addr.WithZone("")
	for _, p := range c.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ClientIP resolves the effective client address: the socket peer, or the
// leftmost X-Forwarded-For entry when the immediate peer is a configured
// trusted proxy. It is the single definition of "who sent this request" shared
// by the HTTP realIP middleware and the websocket handshake, so every per-IP
// ceiling keys on the same identity and a spoofed header is never believed
// from an untrusted hop.
func (c *Config) ClientIP(remoteAddr, forwardedFor string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := host
	if peer, perr := netip.ParseAddr(host); perr == nil && c.TrustsProxy(peer) {
		if fwd := strings.TrimSpace(strings.Split(forwardedFor, ",")[0]); fwd != "" {
			// The entry is a bare address; a proxy that rewrote it with a port
			// or a non-address would otherwise become the rate-limit key, so
			// keep the connection's address in that case.
			if addr, aerr := netip.ParseAddr(fwd); aerr == nil {
				ip = addr.String()
			}
		}
	}
	return ip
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
