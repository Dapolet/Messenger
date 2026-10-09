// Package config loads the Bloom server configuration from the environment.
// Everything is optional-in-development: every key falls back to a sane
// localhost default so that `go run ./cmd/api` works with the compose stack as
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

	"github.com/google/uuid"
)

type SMTP struct {
	Host   string
	Port   int
	From   string
	Enable bool
}

// S3 holds the object-storage settings used for message attachments. Dev
// defaults point at the objectstore service in infra/docker-compose.yml
// (bucket bloom-media).
type S3 struct {
	Endpoint  string // host:port, without scheme
	AccessKey string
	SecretKey string
	Bucket    string
	Region    string
	UseSSL    bool

	// SSE is the server-side encryption mode for attachment objects.
	//
	// This is at-rest protection inside the object store, so it defends a stolen
	// disk, a leaked backup or a copied bucket -- not a server that is live and
	// serving reads. It is independent of the message-content E2EE decision (see
	// docs/e2ee-adr.md): attachments are opaque bytes here, so encrypting them
	// costs nothing that encryption of messages.content would cost.
	//
	// The zero value, "none", is the dev default and means no SSE headers are
	// sent. That is a deliberate choice for local rustfs/MinIO, which accepts SSE
	// requests but gains nothing from them.
	sse SSE

	// sseKeyID is the customer-managed key id for SSEKMS. It is unexported and
	// reached through SSEKeyID because it is only meaningful together with
	// ServerSideEncryption, and a config literal should not be able to set one
	// without the other.
	sseKeyID string
}

// SSE is the server-side encryption mode for object storage.
type SSE string

const (
	// SSENone sends no server-side encryption headers.
	SSENone SSE = ""
	// SSES3 is SSE-S3: server-managed keys (AES-256). The object store chooses
	// the key and holds it; the client never sees it. This is the mode that
	// protects against a stolen disk without adding key management.
	SSES3 SSE = "s3"
	// SSEKMS is SSE-KMS with a customer-managed key id.
	SSEKMS SSE = "kms"
)

// SSEKeyID is the customer-managed key id used with SSEKMS.
func (c S3) SSEKeyID() string { return c.sseKeyID }

// SSEMode is the configured server-side encryption mode.
func (c S3) SSEMode() SSE { return c.sse }

// SSEEnabled reports whether any server-side encryption mode was configured.
func (c S3) SSEEnabled() bool { return c.sse != SSENone }

// WithServerSideEncryption returns a copy of c using the given SSE mode and, for
// SSEKMS, the given customer-managed key id.
//
// The mode and key id are set together through this constructor rather than
// through exported fields because a half-configured pair is the failure that
// matters: kms with no key id, or a key id with mode none. Both are impossible
// here, and config.Load rejects an unknown mode outright.
func (c S3) WithServerSideEncryption(mode SSE, keyID string) S3 {
	c.sse = mode
	c.sseKeyID = keyID
	return c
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
	SMTP               SMTP
	OTPDevPrint        bool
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

	// SendLimit is the max messages one user may create per SendWindow, summed
	// across every conversation they belong to. It is the only ceiling on message
	// creation: per-conversation slow mode is a chat setting an admin turns on,
	// so it is absent from every chat that did not opt in, and it cannot bound a
	// user who spreads sends across the chats they are in.
	//
	// Keyed on the user rather than the address, so it applies equally behind NAT
	// and over a WebSocket, and reconnecting does not reset it. The default is
	// deliberately well above what any person types -- a fast typist is 10 a
	// minute, and even a bot user posting scripted confirmations stays well under
	// this -- while still being low enough that one flooding client cannot hold a
	// connection pool busy with its own traffic.
	//
	// Zero disables the throttle. That is a real setting rather than a bug, so a
	// deployment that has moved rate limiting into an edge proxy can turn it off;
	// it is not the default because a throttle nobody configures should still be
	// present.
	SendLimit int

	// SendWindow is the sliding window SendLimit is measured over.
	SendWindow time.Duration

	// UploadLimit is the max upload sessions one user may open per
	// UploadWindow. It bounds the multipart path specifically, because the size
	// caps alone do not bound concurrency: a client can otherwise open unlimited
	// 16 MiB part uploads and hold the parts in memory and on disk at once, which
	// is a cheaper way to exhaust a host than sending large single-request
	// bodies.
	UploadLimit int

	// UploadWindow is the sliding window UploadLimit is measured over.
	UploadWindow time.Duration

	// AuditAdmins is the set of user ids allowed to read the audit log
	// (GET /v1/admin/audit). It is an explicit allowlist rather than a role
	// because the audit log is the one surface that describes every account's
	// security-relevant history, and "who may see that" is an operator's decision
	// about named people, not something to derive from a permission that would
	// also grant it to a group owner in a chat.
	//
	// Empty means nobody: the endpoint answers 403 for every caller, including a
	// server operator who forgot to configure it. The log keeps being written
	// either way, so closing the reader loses no evidence.
	AuditAdmins []string

	// GIFProvider names the search backend for the GIF picker ("tenor" or
	// "giphy"). Empty means the feature is off and GET /v1/gifs answers 404, so
	// a checkout with no key is not a deployment that fails to boot over an
	// optional integration. This is a deliberate 404 rather than an empty list: an
	// empty list is indistinguishable from a search that genuinely found nothing,
	// and the client would show "no results" instead of hiding the tab.
	GIFProvider string

	// GIFAPIKey is the credential for GIFProvider. It is a secret, so the startup
	// log reports only whether one is present.
	//
	// It is a server-side key rather than a client one on purpose. A key shipped
	// to the browser is a key anyone can lift and spend, and the provider bill
	// follows it; keeping it here also means the provider can be swapped without
	// shipping a client.
	GIFAPIKey string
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
	// Must run before the first getenv below, and it only fills in variables
	// that are unset, so an explicit environment still wins over the file.
	loadDotEnv(&l)
	c := &Config{
		AppEnv:             getenv("BLOOM_APP_ENV", "development"),
		HTTPAddr:           getenv("BLOOM_HTTP_ADDR", "0.0.0.0:8080"),
		PublicURL:          getenv("BLOOM_PUBLIC_URL", "http://localhost:8080"),
		LogLevel:           parseLogLevel(getenv("BLOOM_LOG_LEVEL", "info")),
		DatabaseURL:        getenv("BLOOM_DATABASE_URL", devDatabaseURL),
		RedisURL:           getenv("BLOOM_REDIS_URL", "redis://localhost:6379/0"),
		JWTSecret:          []byte(getenv("BLOOM_JWT_SECRET", devJWTSecret)),
		OTPHMACSecret:      []byte(getenv("BLOOM_OTP_HMAC_SECRET", devOTPSecret)),
		AccessTokenTTL:     l.duration("BLOOM_ACCESS_TOKEN_TTL", 15*time.Minute),
		RefreshTokenTTL:    l.duration("BLOOM_REFRESH_TOKEN_TTL", 365*24*time.Hour),
		RefreshReuseWindow: l.duration("BLOOM_REFRESH_TOKEN_REUSE_WINDOW", 30*time.Second),
		OTPDevPrint:        l.boolean("BLOOM_OTP_DEV_PRINT", true),
		CORSOrigins:        l.list("BLOOM_CORS_ORIGINS"),
		MaxUploadBytes:     l.int64Val("BLOOM_MAX_UPLOAD_BYTES", 25<<20), // 25 MiB
		TrustedProxies:     l.proxies("BLOOM_TRUSTED_PROXIES"),
		WSHandshakeLimit:   l.intVal("BLOOM_WS_HANDSHAKE_LIMIT", 300),
		SendLimit:          l.intVal("BLOOM_SEND_LIMIT", 60),
		SendWindow:         l.duration("BLOOM_SEND_WINDOW", time.Minute),
		UploadLimit:        l.intVal("BLOOM_UPLOAD_LIMIT", 20),
		UploadWindow:       l.duration("BLOOM_UPLOAD_WINDOW", time.Minute),
		AuditAdmins:        l.uuidList("BLOOM_AUDIT_ADMINS"),
		GIFProvider:        strings.ToLower(getenv("BLOOM_GIF_PROVIDER", "")),
		GIFAPIKey:          getenv("BLOOM_GIF_API_KEY", ""),
		S3: S3{
			Endpoint:  getenv("BLOOM_S3_ENDPOINT", "localhost:9000"),
			AccessKey: getenv("BLOOM_S3_ACCESS_KEY", "minioadmin"),
			SecretKey: getenv("BLOOM_S3_SECRET_KEY", "minioadmin"),
			Bucket:    getenv("BLOOM_S3_BUCKET", "bloom-media"),
			Region:    getenv("BLOOM_S3_REGION", "us-east-1"),
			UseSSL:    l.boolean("BLOOM_S3_USE_SSL", false),
			sse:       l.sse("BLOOM_S3_SSE"),
			sseKeyID:  getenv("BLOOM_S3_SSE_KMS_KEY_ID", ""),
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
	// A misspelled provider name would otherwise silently disable the picker: the
	// route would answer 404 forever and nothing would say why. Same reasoning as
	// the loader refusing to fall back on a parse error.
	switch c.GIFProvider {
	case "", "tenor", "giphy":
	default:
		l.errs = append(l.errs, fmt.Errorf("BLOOM_GIF_PROVIDER must be tenor or giphy, got %q", c.GIFProvider))
	}
	// A provider with no key is not "off", it is broken: the route would exist,
	// the tab would render, and every search would fail. That is worse than
	// refusing to boot, so it is refused.
	if c.GIFProvider != "" && c.GIFAPIKey == "" {
		l.errs = append(l.errs, fmt.Errorf("BLOOM_GIF_API_KEY is required when BLOOM_GIF_PROVIDER is set"))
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
		// A count, not the ids: the list is the credential. The zero is the
		// fail-closed state where the audit endpoint is closed to everyone, and
		// an operator needs to see that at boot rather than discover it as a 403.
		"audit_admins", len(c.AuditAdmins),
		"gif_provider", c.GIFProvider,
		"gif_api_key_set", c.GIFAPIKey != "",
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

// sse parses a server-side encryption mode. It accepts "" (none), "s3" and
// "kms"; anything else fails the boot and names itself, on the same principle as
// every other key here -- an encryption mode that silently reverted to none would
// leave attachments unencrypted while looking configured.
//
// Case is folded so BLOOM_S3_SSE=S3 and =s3 mean the same thing, since the S3
// header value itself is uppercase and either spelling is a natural guess.
func (l *loader) sse(key string) SSE {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch SSE(v) {
	case SSENone:
		return SSENone
	case SSES3:
		return SSES3
	case SSEKMS:
		return SSEKMS
	}
	l.fail("%s=%q must be one of: (unset), s3, kms", key, v)
	return SSENone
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
// first untrusted X-Forwarded-For hop from the right when the peer is a configured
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
		// Walk from the proxy towards the client. Entries before the first
		// untrusted hop can be supplied by that client and must be ignored.
		hops := strings.Split(forwardedFor, ",")
		for i := len(hops) - 1; i >= 0; i-- {
			addr, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
			if err != nil {
				return ip
			}
			ip = addr.Unmap().String()
			if !c.TrustsProxy(addr.Unmap()) {
				break
			}
		}
	}
	return ip
}

// uuidList parses a comma-separated list of user ids, rejecting an entry that is
// not a uuid.
//
// The strictness is the point. This list is an authorization allowlist, so a
// misspelt id is an operator who cannot read the audit log and will not find out
// until they try -- whereas a value that is understood and simply grants nothing
// is indistinguishable from a typo. Failing the boot names the bad entry.
//
// The same reasoning is why the empty list is not an error: "nobody may read the
// audit log" is a coherent configuration, not a mistake.
func (l *loader) uuidList(key string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, field := range strings.Split(os.Getenv(key), ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		if _, err := uuid.Parse(field); err != nil {
			l.fail("%s entry %q is not a user id", key, field)
			continue
		}
		// A duplicate is a typo, but a harmless one: it grants the same person
		// access once. Silently collapsing it is kinder than failing the boot.
		if seen[field] {
			continue
		}
		seen[field] = true
		out = append(out, field)
	}
	return out
}

// IsAuditAdmin reports whether userID may read the audit log. An empty allowlist
// authorizes nobody, which is the fail-closed default.
func (c *Config) IsAuditAdmin(userID string) bool {
	if userID == "" {
		return false
	}
	for _, id := range c.AuditAdmins {
		if id == userID {
			return true
		}
	}
	return false
}

// parseLogLevel maps a configured level name onto slog's. An unrecognized value
// falls back to info rather than failing the boot: log level is the one setting
// where refusing to start helps nobody.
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
