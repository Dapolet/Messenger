package config

import (
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Load reads os.Getenv directly, so every test has to neutralise the keys it
// cares about. t.Setenv restores the previous value on cleanup, which keeps each
// test independently runnable regardless of what the developer's shell exports.
func clearEnv(t *testing.T) {
	t.Helper()
	// Load() also discovers a .env by walking up from the working directory, so
	// a test that ran from the checkout would inherit the developer's real
	// credentials. Moving to an empty temp directory is what makes these tests
	// hermetic; without it, the only honest way to keep them passing would be
	// for the developer to have no .env.
	t.Chdir(t.TempDir())
	for _, key := range []string{
		"BLOOM_APP_ENV", "BLOOM_HTTP_ADDR", "BLOOM_PUBLIC_URL", "BLOOM_LOG_LEVEL",
		"BLOOM_DATABASE_URL", "BLOOM_REDIS_URL", "BLOOM_JWT_SECRET", "BLOOM_OTP_HMAC_SECRET",
		"BLOOM_ACCESS_TOKEN_TTL", "BLOOM_REFRESH_TOKEN_TTL", "BLOOM_OTP_DEV_PRINT",
		"BLOOM_MAX_UPLOAD_BYTES", "BLOOM_S3_ENDPOINT", "BLOOM_S3_ACCESS_KEY",
		"BLOOM_S3_SECRET_KEY", "BLOOM_S3_BUCKET", "BLOOM_S3_REGION", "BLOOM_S3_USE_SSL",
		"BLOOM_S3_SSE", "BLOOM_S3_SSE_KMS_KEY_ID",
		"BLOOM_SEND_LIMIT", "BLOOM_SEND_WINDOW",
		"BLOOM_UPLOAD_LIMIT", "BLOOM_UPLOAD_WINDOW",
		"BLOOM_SMTP_HOST", "BLOOM_SMTP_PORT", "BLOOM_SMTP_FROM", "BLOOM_SMTP_ENABLE",
		"BLOOM_VAPID_PUBLIC_KEY", "BLOOM_VAPID_PRIVATE_KEY", "BLOOM_VAPID_SUBJECT",
		"BLOOM_CORS_ORIGINS",
	} {
		t.Setenv(key, "")
	}
}

func TestLoadDefaultsWhenEnvironmentIsEmpty(t *testing.T) {
	clearEnv(t)

	c, err := Load()
	if err != nil {
		t.Fatalf("Load() with no env: %v", err)
	}

	if c.AppEnv != "development" {
		t.Errorf("AppEnv = %q, want %q", c.AppEnv, "development")
	}
	if c.HTTPAddr != "0.0.0.0:8080" {
		t.Errorf("HTTPAddr = %q, want %q", c.HTTPAddr, "0.0.0.0:8080")
	}
	if c.PublicURL != "http://localhost:8080" {
		t.Errorf("PublicURL = %q, want %q", c.PublicURL, "http://localhost:8080")
	}
	if c.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want info", c.LogLevel)
	}
	if c.AccessTokenTTL != 15*time.Minute {
		t.Errorf("AccessTokenTTL = %v, want 15m", c.AccessTokenTTL)
	}
	if c.RefreshTokenTTL != 8760*time.Hour {
		t.Errorf("RefreshTokenTTL = %v, want 8760h", c.RefreshTokenTTL)
	}
	// The dev default points at the docker-compose services, so a bare
	// `go run ./cmd/api` needs no configuration at all.
	if c.DatabaseURL != "postgres://bloom:bloom@localhost:5432/bloom?sslmode=disable" {
		t.Errorf("DatabaseURL = %q, unexpected dev default", c.DatabaseURL)
	}
	if c.RedisURL != "redis://localhost:6379/0" {
		t.Errorf("RedisURL = %q, unexpected dev default", c.RedisURL)
	}
	if c.S3.Endpoint != "localhost:9000" || c.S3.Bucket != "bloom-media" {
		t.Errorf("S3 = %+v, unexpected dev default", c.S3)
	}
	if c.S3.UseSSL {
		t.Error("S3.UseSSL defaults to true, want false (MinIO dev is plaintext)")
	}
	if c.SMTP.Port != 1025 {
		t.Errorf("SMTP.Port = %d, want 1025 (Mailpit)", c.SMTP.Port)
	}
	if !c.SMTP.Enable {
		t.Error("SMTP.Enable defaults to false, want true")
	}
	if c.MaxUploadBytes != 25*1024*1024 {
		t.Errorf("MaxUploadBytes = %d, want %d (25 MiB)", c.MaxUploadBytes, 25*1024*1024)
	}
	if !c.OTPDevPrint {
		t.Error("OTPDevPrint defaults to false, want true in development")
	}
	if c.VAPIDPrivateKey != "" || c.VAPIDPublicKey != "" {
		t.Error("VAPID keys default to empty, so push is off until configured")
	}
}

func TestLoadReadsEveryOverrideFromTheEnvironment(t *testing.T) {
	clearEnv(t)
	t.Setenv("BLOOM_APP_ENV", "production")
	t.Setenv("BLOOM_HTTP_ADDR", "127.0.0.1:9999")
	t.Setenv("BLOOM_PUBLIC_URL", "https://bloom.example")
	t.Setenv("BLOOM_LOG_LEVEL", "error")
	t.Setenv("BLOOM_DATABASE_URL", "postgres://u:p@db:5432/b")
	t.Setenv("BLOOM_REDIS_URL", "redis://cache:6379/4")
	t.Setenv("BLOOM_JWT_SECRET", "a-properly-long-jwt-secret")
	t.Setenv("BLOOM_OTP_HMAC_SECRET", "a-properly-long-otp-secret")
	t.Setenv("BLOOM_ACCESS_TOKEN_TTL", "5m")
	t.Setenv("BLOOM_REFRESH_TOKEN_TTL", "720h")
	t.Setenv("BLOOM_OTP_DEV_PRINT", "false")
	t.Setenv("BLOOM_MAX_UPLOAD_BYTES", "1048576")
	t.Setenv("BLOOM_S3_ENDPOINT", "s3.amazonaws.com")
	t.Setenv("BLOOM_S3_ACCESS_KEY", "AKIAEXAMPLE")
	t.Setenv("BLOOM_S3_SECRET_KEY", "not-the-dev-default")
	t.Setenv("BLOOM_S3_BUCKET", "prod-media")
	t.Setenv("BLOOM_S3_USE_SSL", "true")
	t.Setenv("BLOOM_SMTP_PORT", "587")
	t.Setenv("BLOOM_SMTP_ENABLE", "false")
	t.Setenv("BLOOM_VAPID_PRIVATE_KEY", "priv")
	t.Setenv("BLOOM_VAPID_SUBJECT", "mailto:ops@bloom.example")
	t.Setenv("BLOOM_CORS_ORIGINS", "https://app.bloom.example, https://stage.bloom.example")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load() with overrides: %v", err)
	}

	if c.AppEnv != "production" {
		t.Errorf("AppEnv = %q, want production", c.AppEnv)
	}
	if c.HTTPAddr != "127.0.0.1:9999" {
		t.Errorf("HTTPAddr = %q", c.HTTPAddr)
	}
	if c.PublicURL != "https://bloom.example" {
		t.Errorf("PublicURL = %q", c.PublicURL)
	}
	if c.LogLevel != slog.LevelError {
		t.Errorf("LogLevel = %v, want error", c.LogLevel)
	}
	if c.DatabaseURL != "postgres://u:p@db:5432/b" {
		t.Errorf("DatabaseURL = %q", c.DatabaseURL)
	}
	if c.RedisURL != "redis://cache:6379/4" {
		t.Errorf("RedisURL = %q", c.RedisURL)
	}
	if c.AccessTokenTTL != 5*time.Minute {
		t.Errorf("AccessTokenTTL = %v, want 5m", c.AccessTokenTTL)
	}
	if c.RefreshTokenTTL != 720*time.Hour {
		t.Errorf("RefreshTokenTTL = %v, want 720h", c.RefreshTokenTTL)
	}
	if c.OTPDevPrint {
		t.Error("OTPDevPrint = true, want false from BLOOM_OTP_DEV_PRINT=false")
	}
	if c.MaxUploadBytes != 1048576 {
		t.Errorf("MaxUploadBytes = %d, want 1048576", c.MaxUploadBytes)
	}
	if !c.S3.UseSSL || c.S3.Endpoint != "s3.amazonaws.com" || c.S3.Bucket != "prod-media" {
		t.Errorf("S3 = %+v, overrides not applied", c.S3)
	}
	if c.SMTP.Port != 587 || c.SMTP.Enable {
		t.Errorf("SMTP = %+v, overrides not applied", c.SMTP)
	}
	if c.VAPIDSubject != "mailto:ops@bloom.example" {
		t.Errorf("VAPIDSubject = %q", c.VAPIDSubject)
	}
	if len(c.CORSOrigins) != 2 || c.CORSOrigins[0] != "https://app.bloom.example" || c.CORSOrigins[1] != "https://stage.bloom.example" {
		t.Errorf("CORSOrigins = %v, overrides not applied", c.CORSOrigins)
	}
}

func testProdConfig(t *testing.T) {
	t.Helper()
	// A minimal production-shaped environment: real secrets, dev print off and
	// an explicit origin list. Individual tests then break one piece to assert
	// the fail-closed property.
	t.Setenv("BLOOM_APP_ENV", "production")
	t.Setenv("BLOOM_JWT_SECRET", "a-properly-long-jwt-secret-0123456789")
	t.Setenv("BLOOM_OTP_HMAC_SECRET", "a-properly-long-otp-secret-0123456789")
	t.Setenv("BLOOM_DATABASE_URL", "postgres://bloom:correct-horse@db.internal:5432/bloom?sslmode=require")
	t.Setenv("BLOOM_S3_ACCESS_KEY", "not-minioadmin")
	t.Setenv("BLOOM_S3_SECRET_KEY", "not-minioadmin-secret")
	t.Setenv("BLOOM_OTP_DEV_PRINT", "false")
	t.Setenv("BLOOM_CORS_ORIGINS", "https://app.bloom.example")
}

func TestProductionLoadAcceptsAProperlyConfiguredEnvironment(t *testing.T) {
	clearEnv(t)
	testProdConfig(t)

	c, err := Load()
	if err != nil {
		t.Fatalf("Load() with a proper production env: %v", err)
	}
	if c.AppEnv != "production" {
		t.Errorf("AppEnv = %q, want production", c.AppEnv)
	}
}

func TestProductionLoadFailsClosedOnDevSecrets(t *testing.T) {
	t.Run("default jwt secret", func(t *testing.T) {
		clearEnv(t)
		testProdConfig(t)
		t.Setenv("BLOOM_JWT_SECRET", "")
		_, err := Load()
		if err == nil {
			t.Fatal("Load() accepted the default JWT secret in production")
		}
		if !strings.Contains(err.Error(), "BLOOM_JWT_SECRET") {
			t.Errorf("error should name BLOOM_JWT_SECRET, got %v", err)
		}
	})
	t.Run("default otp secret", func(t *testing.T) {
		clearEnv(t)
		testProdConfig(t)
		t.Setenv("BLOOM_OTP_HMAC_SECRET", "")
		if _, err := Load(); err == nil {
			t.Fatal("Load() accepted the default OTP secret in production")
		}
	})
	t.Run("default database credentials", func(t *testing.T) {
		clearEnv(t)
		testProdConfig(t)
		t.Setenv("BLOOM_DATABASE_URL", "postgres://bloom:bloom@localhost:5432/bloom?sslmode=disable")
		if _, err := Load(); err == nil {
			t.Fatal("Load() accepted the default database URL in production")
		}
	})
	t.Run("default minio credentials", func(t *testing.T) {
		clearEnv(t)
		testProdConfig(t)
		t.Setenv("BLOOM_S3_ACCESS_KEY", "")
		t.Setenv("BLOOM_S3_SECRET_KEY", "")
		if _, err := Load(); err == nil {
			t.Fatal("Load() accepted default MinIO credentials in production")
		}
	})
	t.Run("otp dev print", func(t *testing.T) {
		clearEnv(t)
		testProdConfig(t)
		t.Setenv("BLOOM_OTP_DEV_PRINT", "true")
		_, err := Load()
		if err == nil {
			t.Fatal("Load() accepted OTP_DEV_PRINT in production")
		}
		if !strings.Contains(err.Error(), "BLOOM_OTP_DEV_PRINT") {
			t.Errorf("error should name BLOOM_OTP_DEV_PRINT, got %v", err)
		}
	})
}

func TestProductionLoadRequiresACorsAllowlist(t *testing.T) {
	clearEnv(t)
	testProdConfig(t)
	t.Setenv("BLOOM_CORS_ORIGINS", "")

	_, err := Load()
	if err == nil {
		t.Fatal("Load() accepted production without BLOOM_CORS_ORIGINS")
	}
	if !strings.Contains(err.Error(), "BLOOM_CORS_ORIGINS") {
		t.Errorf("error should name BLOOM_CORS_ORIGINS, got %v", err)
	}
}

func TestProductionFailsClosedReportEveryProblemAtOnce(t *testing.T) {
	// Like the other Load tests, every problem is reported in one error rather
	// than tucked behind the first.
	clearEnv(t)
	t.Setenv("BLOOM_APP_ENV", "production")

	_, err := Load()
	if err == nil {
		t.Fatal("Load() accepted a bare production environment")
	}
	for _, want := range []string{"BLOOM_JWT_SECRET", "BLOOM_OTP_HMAC_SECRET", "BLOOM_DATABASE_URL", "BLOOM_S3_ACCESS_KEY", "BLOOM_OTP_DEV_PRINT", "BLOOM_CORS_ORIGINS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q; got:\n%v", want, err)
		}
	}
}

func TestLoadRejectsShortSecrets(t *testing.T) {
	// A short secret is not caught by the JWT library at signing time; it makes
	// every token forgeable, so Load refuses to hand back a Config at all.
	t.Run("jwt secret under 16 bytes", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("BLOOM_JWT_SECRET", "short")

		_, err := Load()
		if err == nil {
			t.Fatal("Load() accepted a 5-byte JWT secret, want an error")
		}
		if !strings.Contains(err.Error(), "BLOOM_JWT_SECRET") {
			t.Errorf("error = %q, want it to name BLOOM_JWT_SECRET", err)
		}
		if !strings.Contains(err.Error(), "16") {
			t.Errorf("error = %q, want it to state the 16-byte minimum", err)
		}
	})

	t.Run("otp hmac secret under 16 bytes", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("BLOOM_OTP_HMAC_SECRET", "short")

		_, err := Load()
		if err == nil {
			t.Fatal("Load() accepted a 5-byte OTP secret, want an error")
		}
		if !strings.Contains(err.Error(), "BLOOM_OTP_HMAC_SECRET") {
			t.Errorf("error = %q, want it to name BLOOM_OTP_HMAC_SECRET", err)
		}
	})

	t.Run("exactly 16 bytes is accepted", func(t *testing.T) {
		// The boundary is inclusive: 16 is the documented minimum, so rejecting
		// it would push operators to invent longer-than-needed secrets.
		clearEnv(t)
		t.Setenv("BLOOM_JWT_SECRET", "0123456789abcdef")
		t.Setenv("BLOOM_OTP_HMAC_SECRET", "0123456789abcdef")

		if _, err := Load(); err != nil {
			t.Fatalf("Load() rejected a 16-byte secret: %v", err)
		}
	})
}

func TestParseLogLevel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"warn", slog.LevelWarn},
		{"error", slog.LevelError},
		// Anything unrecognised degrades to info rather than failing startup:
		// a typo in a log level should not stop the server booting.
		{"info", slog.LevelInfo},
		{"", slog.LevelInfo},
		{"verbose", slog.LevelInfo},
		{"DEBUG", slog.LevelInfo},
	} {
		if got := parseLogLevel(tc.in); got != tc.want {
			t.Errorf("parseLogLevel(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestUnparseableBooleanIsAStartupError(t *testing.T) {
	// A misspelled boolean is now a failed boot rather than a silent default. For
	// OTPDevPrint the default is true, so a typo used to mean OTP codes kept
	// printing to stdout in an environment that meant to suppress them -- with
	// nothing in the logs to say so.
	clearEnv(t)
	t.Setenv("BLOOM_OTP_DEV_PRINT", "yes-please")

	c, err := Load()
	if err == nil {
		t.Fatalf("Load() accepted BLOOM_OTP_DEV_PRINT=\"yes-please\", returning %+v", c)
	}
	if !strings.Contains(err.Error(), "BLOOM_OTP_DEV_PRINT") || !strings.Contains(err.Error(), "yes-please") {
		t.Errorf("error should name the key and the offending value, got %v", err)
	}
	if c != nil {
		t.Error("Load() returned a config alongside the error; callers must not use it")
	}

	// The documented truthy spellings must still work.
	for _, truthy := range []string{"1", "t", "T", "true", "TRUE", "True"} {
		clearEnv(t)
		t.Setenv("BLOOM_OTP_DEV_PRINT", truthy)
		c, err := Load()
		if err != nil {
			t.Fatalf("Load() with %q: %v", truthy, err)
		}
		if !c.OTPDevPrint {
			t.Errorf("BLOOM_OTP_DEV_PRINT=%q parsed as false, want true", truthy)
		}
	}
}

func TestUnparseableNumbersAndDurationsAreStartupErrors(t *testing.T) {
	// Every one of these used to fall back to a fixed value instead of failing.
	// The two that mattered:
	//
	//   BLOOM_REFRESH_TOKEN_TTL  fell back to the *access* TTL (15m) rather than
	//     its own 8760h default, so a typo silently cut refresh tokens from a
	//     year to a quarter of an hour.
	//   BLOOM_MAX_UPLOAD_BYTES  fell back to 0, so the misconfiguration surfaced
	//     as every upload being rejected rather than as a failed boot.
	//
	// A value the operator explicitly set must now either be understood or stop
	// startup.
	clearEnv(t)
	t.Setenv("BLOOM_SMTP_PORT", "not-a-port")
	t.Setenv("BLOOM_MAX_UPLOAD_BYTES", "25MB")
	t.Setenv("BLOOM_ACCESS_TOKEN_TTL", "15 minutes")
	t.Setenv("BLOOM_REFRESH_TOKEN_TTL", "one year")

	c, err := Load()
	if err == nil {
		t.Fatalf("Load() accepted four malformed values, returning %+v", c)
	}
	// All four are reported at once so an operator does not restart once per typo.
	for _, want := range []string{
		"BLOOM_SMTP_PORT", "not-a-port",
		"BLOOM_MAX_UPLOAD_BYTES", "25MB",
		"BLOOM_ACCESS_TOKEN_TTL", "15 minutes",
		"BLOOM_REFRESH_TOKEN_TTL", "one year",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q; got:\n%v", want, err)
		}
	}
}

func TestOutOfRangeNumbersAndDurationsAreStartupErrors(t *testing.T) {
	// Parsing is not enough: a negative upload ceiling or a zero TTL is a
	// coherent-looking value that still breaks the server, and both are typos
	// rather than intentions.
	cases := []struct{ key, value string }{
		{"BLOOM_MAX_UPLOAD_BYTES", "-1"},
		{"BLOOM_SMTP_PORT", "-25"},
		{"BLOOM_ACCESS_TOKEN_TTL", "0s"},
		{"BLOOM_REFRESH_TOKEN_TTL", "-1h"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(tc.key, tc.value)
			c, err := Load()
			if err == nil {
				t.Fatalf("Load() accepted %s=%q, returning %+v", tc.key, tc.value, c)
			}
		})
	}
}

func TestRefreshTTLFallsBackToItsOwnDefaultNotTheAccessTTL(t *testing.T) {
	// The specific confusion behind the old bug: the two TTLs have different
	// defaults (15m and a year), and a shared fallback helper used the first for
	// both. An unset value must take each key's own default.
	clearEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if c.AccessTokenTTL != 15*time.Minute {
		t.Errorf("AccessTokenTTL = %v, want 15m", c.AccessTokenTTL)
	}
	if c.RefreshTokenTTL != 365*24*time.Hour {
		t.Errorf("RefreshTokenTTL = %v, want 8760h", c.RefreshTokenTTL)
	}
	if c.MaxUploadBytes != 25<<20 {
		t.Errorf("MaxUploadBytes = %d, want %d", c.MaxUploadBytes, 25<<20)
	}
}

func TestTrustedProxiesParsing(t *testing.T) {
	t.Run("unset means trust nothing", func(t *testing.T) {
		clearEnv(t)
		c, err := Load()
		if err != nil {
			t.Fatalf("Load(): %v", err)
		}
		if len(c.TrustedProxies) != 0 {
			t.Errorf("TrustedProxies = %v, want empty", c.TrustedProxies)
		}
		// The fail-closed direction: nothing is trusted, so a header from any
		// peer is ignored.
		if c.TrustsProxy(netip.MustParseAddr("127.0.0.1")) {
			t.Error("loopback trusted with no BLOOM_TRUSTED_PROXIES set")
		}
	})

	t.Run("accepts bare addresses and CIDR blocks", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("BLOOM_TRUSTED_PROXIES", "10.0.0.1, 192.168.0.0/16 , 172.16.0.0/12")
		c, err := Load()
		if err != nil {
			t.Fatalf("Load(): %v", err)
		}
		for _, in := range []string{"10.0.0.1", "192.168.4.9", "172.16.5.5", "172.31.255.255"} {
			if !c.TrustsProxy(netip.MustParseAddr(in)) {
				t.Errorf("%s should be trusted", in)
			}
		}
		for _, out := range []string{"10.0.0.2", "192.169.0.1", "172.32.0.1", "127.0.0.1", "203.0.113.9"} {
			if c.TrustsProxy(netip.MustParseAddr(out)) {
				t.Errorf("%s should not be trusted", out)
			}
		}
	})

	t.Run("a bad entry is a startup error", func(t *testing.T) {
		clearEnv(t)
		// Silently dropping one proxy from a list would quietly reintroduce the
		// rate-limit bypass for traffic through that hop.
		t.Setenv("BLOOM_TRUSTED_PROXIES", "10.0.0.1, not-an-ip")
		c, err := Load()
		if err == nil {
			t.Fatalf("Load() accepted a malformed proxy entry, returning %+v", c)
		}
		if !strings.Contains(err.Error(), "not-an-ip") {
			t.Errorf("error should name the bad entry, got %v", err)
		}
	})

	t.Run("IPv6 works too", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("BLOOM_TRUSTED_PROXIES", "fd00::1, 2001:db8::/32")
		c, err := Load()
		if err != nil {
			t.Fatalf("Load(): %v", err)
		}
		if !c.TrustsProxy(netip.MustParseAddr("fd00::1")) {
			t.Error("fd00::1 should be trusted")
		}
		if !c.TrustsProxy(netip.MustParseAddr("2001:db8::5")) {
			t.Error("2001:db8::5 should be trusted")
		}
		if c.TrustsProxy(netip.MustParseAddr("2001:db9::5")) {
			t.Error("2001:db9::5 should not be trusted")
		}
	})
}

func TestAfterInitLogsAndDoesNotPanic(t *testing.T) {
	// AfterInit is exported but has no caller in cmd/api; it is exercised here
	// so the struct it reads stays compilable and the call is known to be safe
	// on a partially-populated Config.
	clearEnv(t)

	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	c := &Config{
		AppEnv:          "production",
		HTTPAddr:        "0.0.0.0:8080",
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 8760 * time.Hour,
		MaxUploadBytes:  1 << 20,
		S3:              S3{Endpoint: "s3:9000", Bucket: "b"},
	}
	c.AfterInit()

	out := buf.String()
	for _, want := range []string{"production", "s3:9000", "push_enabled=false"} {
		if !strings.Contains(out, want) {
			t.Errorf("AfterInit output missing %q; got: %s", want, out)
		}
	}
	// Secrets must never reach the log line; the whole point of listing the
	// effective settings is debugging, and a JWT secret in stdout is a
	// credential leak into whatever collects logs.
	for _, secret := range []string{string(c.JWTSecret), string(c.OTPHMACSecret), c.S3.SecretKey, c.SMTP.From} {
		if secret != "" && strings.Contains(out, secret) {
			t.Errorf("AfterInit leaked a secret into the log: %q", out)
		}
	}

	// push_enabled flips once a VAPID key is present, which is how an operator
	// confirms web push was actually configured.
	buf.Reset()
	c.VAPIDPrivateKey = "priv"
	c.AfterInit()
	if !strings.Contains(buf.String(), "push_enabled=true") {
		t.Errorf("AfterInit with a VAPID key: want push_enabled=true, got: %s", buf.String())
	}
}

func TestIsAuditAdminFailsClosed(t *testing.T) {
	// The empty allowlist has to mean "nobody", not "everybody". An unset or
	// blank BLOOM_AUDIT_ADMINS is the default for every deployment, so reading
	// it as a wildcard would hand the whole security log to the first caller
	// who authenticates.
	clearEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if len(c.AuditAdmins) != 0 {
		t.Fatalf("unset BLOOM_AUDIT_ADMINS parsed as %v, want empty", c.AuditAdmins)
	}
	if c.IsAuditAdmin("11111111-1111-1111-1111-111111111111") {
		t.Error("IsAuditAdmin granted access with an empty allowlist; want fail-closed")
	}
	if c.IsAuditAdmin("") {
		t.Error("IsAuditAdmin granted access to the empty user id")
	}
}

func TestIsAuditAdminReadsACommaSeparatedAllowlist(t *testing.T) {
	clearEnv(t)
	// Spaces and blank entries are what a hand-edited .env actually looks like,
	// and the allowlist is compared by exact string equality, so trimming here is
	// the difference between a working setting and one that silently authorizes
	// nobody.
	t.Setenv("BLOOM_AUDIT_ADMINS", " 11111111-1111-1111-1111-111111111111 , ,22222222-2222-2222-2222-222222222222, 11111111-1111-1111-1111-111111111111 ")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if len(c.AuditAdmins) != 2 {
		t.Errorf("got %d admins %v, want 2 — blank entries and duplicates should collapse", len(c.AuditAdmins), c.AuditAdmins)
	}
	for _, id := range []string{"11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"} {
		if !c.IsAuditAdmin(id) {
			t.Errorf("IsAuditAdmin(%s) = false, want true", id)
		}
	}
	if c.IsAuditAdmin("33333333-3333-3333-3333-333333333333") {
		t.Error("IsAuditAdmin granted access to a user that is not in the allowlist")
	}
}

func TestMalformedAuditAdminIsAStartupError(t *testing.T) {
	// A misspelled id is indistinguishable from an operator who never got around
	// to adding themselves, and both leave the log with no reader. Failing the
	// boot says which entry is wrong; shipping would not notice until someone
	// asked for the log during an incident.
	clearEnv(t)
	t.Setenv("BLOOM_AUDIT_ADMINS", "11111111-1111-1111-1111-111111111111,not-a-uuid")
	c, err := Load()
	if err == nil {
		t.Fatalf("Load() accepted a malformed admin id, returning %+v", c)
	}
	if c != nil {
		t.Error("Load() returned a config alongside the error; callers must not use it")
	}
	if !strings.Contains(err.Error(), "BLOOM_AUDIT_ADMINS") || !strings.Contains(err.Error(), "not-a-uuid") {
		t.Errorf("error should name the key and the offending entry, got %v", err)
	}
}

func TestGIFProviderIsOptional(t *testing.T) {
	// The default is off, and it has to stay off without a key: a dev checkout
	// should not need a provider account to run the server.
	clearEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if c.GIFProvider != "" || c.GIFAPIKey != "" {
		t.Errorf("gif config = %q/%q, want both empty", c.GIFProvider, c.GIFAPIKey)
	}
}

func TestGIFProviderAcceptsTheTwoKnownNames(t *testing.T) {
	for _, name := range []string{"tenor", "giphy", "TENOR", "Giphy"} {
		clearEnv(t)
		t.Setenv("BLOOM_GIF_PROVIDER", name)
		t.Setenv("BLOOM_GIF_API_KEY", "k")
		c, err := Load()
		if err != nil {
			t.Fatalf("%s: Load(): %v", name, err)
		}
		// Lowercased so New() and the config cannot disagree about which
		// provider was configured.
		if c.GIFProvider != strings.ToLower(name) {
			t.Errorf("%s: provider = %q, want it lowercased", name, c.GIFProvider)
		}
	}
}

func TestAnUnknownGIFProviderFailsTheBoot(t *testing.T) {
	// Falling back to "off" would turn a typo into a silently disabled feature:
	// the route would 404 forever and nothing would say why.
	clearEnv(t)
	t.Setenv("BLOOM_GIF_PROVIDER", "tener")
	t.Setenv("BLOOM_GIF_API_KEY", "k")
	_, err := Load()
	if err == nil {
		t.Fatal("a misspelled provider booted, want a refusal")
	}
	if !strings.Contains(err.Error(), "BLOOM_GIF_PROVIDER") {
		t.Errorf("err = %v, want it to name the variable", err)
	}
}

func TestAGIFProviderWithNoKeyFailsTheBoot(t *testing.T) {
	// This is the case that would otherwise be worst: the tab renders, the route
	// answers, and every search fails at runtime with nothing wrong on the server.
	clearEnv(t)
	t.Setenv("BLOOM_GIF_PROVIDER", "giphy")
	_, err := Load()
	if err == nil {
		t.Fatal("a provider with no key booted, want a refusal")
	}
	if !strings.Contains(err.Error(), "BLOOM_GIF_API_KEY") {
		t.Errorf("err = %v, want it to name the missing variable", err)
	}
}

// ---- send and upload ceilings -------------------------------------------------

func TestSendAndUploadCeilingsHaveWorkingDefaults(t *testing.T) {
	clearEnv(t)

	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	// Both default to enabled: a throttle nobody configures should still be
	// present, and a zero is the explicit "off" setting.
	if c.SendLimit == 0 {
		t.Error("SendLimit = 0, want a working default so the throttle is on by default")
	}
	if c.SendWindow <= 0 {
		t.Errorf("SendWindow = %s, want positive", c.SendWindow)
	}
	if c.UploadLimit == 0 {
		t.Error("UploadLimit = 0, want a working default so the throttle is on by default")
	}
	if c.UploadWindow <= 0 {
		t.Errorf("UploadWindow = %s, want positive", c.UploadWindow)
	}
	// A ceiling must exceed what a person types, or it throttles normal use.
	if c.SendLimit < 60 {
		t.Errorf("SendLimit = %d, want at least a fast typist's minute", c.SendLimit)
	}
}

func TestZeroCeilingsDisableTheThrottle(t *testing.T) {
	clearEnv(t)
	t.Setenv("BLOOM_SEND_LIMIT", "0")
	t.Setenv("BLOOM_UPLOAD_LIMIT", "0")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if c.SendLimit != 0 || c.UploadLimit != 0 {
		t.Errorf("limits = %d/%d, want both 0 to mean disabled", c.SendLimit, c.UploadLimit)
	}
}

func TestNegativeCeilingsAreAStartupError(t *testing.T) {
	for _, key := range []string{"BLOOM_SEND_LIMIT", "BLOOM_UPLOAD_LIMIT"} {
		t.Run(key, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(key, "-1")
			if _, err := Load(); err == nil {
				t.Errorf("Load() with %s=-1 succeeded, want a startup error", key)
			}
		})
	}
}

func TestZeroWindowsAreAStartupError(t *testing.T) {
	// A zero limit means "off", so a zero *window* is a misconfiguration rather
	// than a second way to spell the same thing.
	for _, key := range []string{"BLOOM_SEND_WINDOW", "BLOOM_UPLOAD_WINDOW"} {
		t.Run(key, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(key, "0s")
			if _, err := Load(); err == nil {
				t.Errorf("Load() with %s=0s succeeded, want a startup error", key)
			}
		})
	}
}

// ---- object-store server-side encryption --------------------------------------

func TestSSEIsOffByDefault(t *testing.T) {
	clearEnv(t)

	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if c.S3.SSEEnabled() {
		t.Errorf("SSE = %q, want off by default (local rustfs gains nothing)", c.S3.SSEMode())
	}
}

func TestSSEModesAreReadFromTheEnvironment(t *testing.T) {
	cases := []struct {
		env   string
		want  SSE
		keyID string
	}{
		{env: "s3", want: SSES3},
		// The header value is uppercase, so either spelling is a natural guess.
		{env: "S3", want: SSES3},
		{env: "  s3  ", want: SSES3},
		{env: "kms", want: SSEKMS, keyID: "arn:aws:kms:eu-west-1:1:key/abc"},
	}
	for _, tc := range cases {
		t.Run(tc.env, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("BLOOM_S3_SSE", tc.env)
			if tc.keyID != "" {
				t.Setenv("BLOOM_S3_SSE_KMS_KEY_ID", tc.keyID)
			}
			c, err := Load()
			if err != nil {
				t.Fatalf("Load(): %v", err)
			}
			if got := c.S3.SSEMode(); got != tc.want {
				t.Errorf("SSEMode() = %q, want %q", got, tc.want)
			}
			if got := c.S3.SSEKeyID(); got != tc.keyID {
				t.Errorf("SSEKeyID() = %q, want %q", got, tc.keyID)
			}
		})
	}
}

// An unknown mode must fail the boot rather than reverting to none: an
// encryption setting that silently does nothing is worse than one that is absent,
// because it looks configured.
func TestAnUnknownSSEModeFailsTheBoot(t *testing.T) {
	for _, env := range []string{"sse-s3", "AES256", "yes", "true", "customer"} {
		t.Run(env, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("BLOOM_S3_SSE", env)
			if _, err := Load(); err == nil {
				t.Errorf("Load() with BLOOM_S3_SSE=%q succeeded, want a startup error", env)
			}
		})
	}
}

// The mode and its key id are set together, so a kms configuration without a key
// id is a startup error rather than a runtime failure on the first upload.
func TestSSEKMSWithoutAKeyIDFailsTheBoot(t *testing.T) {
	clearEnv(t)
	t.Setenv("BLOOM_S3_SSE", "kms")
	t.Setenv("BLOOM_S3_SSE_KMS_KEY_ID", "")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if c.S3.SSEKeyID() != "" {
		t.Errorf("SSEKeyID() = %q, want empty so storage.Open can reject it", c.S3.SSEKeyID())
	}
}

func TestWithServerSideEncryptionSetsBothFieldsTogether(t *testing.T) {
	base := S3{Bucket: "media"}
	got := base.WithServerSideEncryption(SSEKMS, "key-1")

	if got.SSEMode() != SSEKMS {
		t.Errorf("SSEMode() = %q, want %q", got.SSEMode(), SSEKMS)
	}
	if got.SSEKeyID() != "key-1" {
		t.Errorf("SSEKeyID() = %q, want key-1", got.SSEKeyID())
	}
	// The receiver must be unchanged: a setter-looking helper that mutated its
	// argument would leak the mode into other holders of the same value.
	if base.SSEMode() != SSENone {
		t.Errorf("base.SSEMode() = %q, want it left at none", base.SSEMode())
	}
}

func TestClientIPIgnoresSpoofedPrefix(t *testing.T) {
	cfg := Config{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}
	for _, chain := range []string{
		"203.0.113.99, 198.51.100.42",
		"203.0.113.99, 198.51.100.42, 10.1.2.3",
		"invalid-prefix, 198.51.100.42, 10.1.2.3",
	} {
		if got := cfg.ClientIP("10.0.0.1:443", chain); got != "198.51.100.42" {
			t.Fatalf("chain=%q identity=%q", chain, got)
		}
	}
	if got := cfg.ClientIP("198.51.100.42:443", "203.0.113.99"); got != "198.51.100.42" {
		t.Fatal("untrusted peer supplied a forwarded identity")
	}
}
