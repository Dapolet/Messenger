package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeEnv plants a .env at the root of a temp tree, chdirs into a nested
// directory beneath it, and registers every key the file mentions with t.Setenv.
//
// The chdir is the point: `dev:server` runs `go run` from apps/server while the
// file lives at the checkout root, so exercising discovery means being below it.
//
// Registering the keys first is what makes these tests safe. Load writes the
// file's values into the process environment with os.Setenv, and t.Setenv's
// cleanup fires after the test whatever Load did in between. Because cleanups
// run last-registered-first, a test that later sets a real value on top still
// ends up back at the value the key had before the test began.
func writeEnv(t *testing.T, contents string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, dotEnvName)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	for line := range strings.SplitSeq(contents, "\n") {
		key, _, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(strings.TrimPrefix(key, "export "))
		if os.Getenv(key) != "" {
			// The test set a real value on purpose, which is usually the
			// subject of the test. Blanking it here would replace the thing
			// under test with the empty string the loader ignores.
			continue
		}
		t.Setenv(key, "")
	}
	work := filepath.Join(root, "apps", "server")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}
	t.Chdir(work)
	return path
}

func TestLoadDotEnvDiscoversTheFileAboveTheWorkingDirectory(t *testing.T) {
	t.Setenv("BLOOM_S3_SECRET_KEY", "")
	writeEnv(t, "BLOOM_S3_SECRET_KEY=from-the-file\n")

	var l loader
	loadDotEnv(&l)

	if len(l.errs) != 0 {
		t.Fatalf("loadDotEnv errors: %v", l.errs)
	}
	if got := os.Getenv("BLOOM_S3_SECRET_KEY"); got != "from-the-file" {
		t.Errorf("BLOOM_S3_SECRET_KEY = %q, want %q", got, "from-the-file")
	}
}

func TestLoadDotEnvNeverOverwritesTheRealEnvironment(t *testing.T) {
	t.Setenv("BLOOM_S3_SECRET_KEY", "from-the-shell")
	writeEnv(t, "BLOOM_S3_SECRET_KEY=from-the-file\n")

	var l loader
	loadDotEnv(&l)

	if got := os.Getenv("BLOOM_S3_SECRET_KEY"); got != "from-the-shell" {
		t.Errorf("BLOOM_S3_SECRET_KEY = %q, want the shell's %q", got, "from-the-shell")
	}
}

func TestLoadDotEnvIgnoresTheFileInProduction(t *testing.T) {
	// A real environment already declaring production is the strongest signal
	// that a file beside the binary is not meant to steer this process.
	t.Setenv("BLOOM_APP_ENV", "production")
	t.Setenv("BLOOM_S3_SECRET_KEY", "")
	writeEnv(t, "BLOOM_S3_SECRET_KEY=from-the-file\n")

	var l loader
	loadDotEnv(&l)

	if got := os.Getenv("BLOOM_S3_SECRET_KEY"); got != "" {
		t.Errorf("BLOOM_S3_SECRET_KEY = %q, want it left unset in production", got)
	}
}

func TestLoadDotEnvHonoursAnExplicitEnvFilePath(t *testing.T) {
	t.Setenv("BLOOM_S3_SECRET_KEY", "")
	// Outside the working directory entirely, which discovery would not find.
	explicit := filepath.Join(t.TempDir(), "somewhere-else.env")
	if err := os.WriteFile(explicit, []byte("BLOOM_S3_SECRET_KEY=explicit\n"), 0o600); err != nil {
		t.Fatalf("write explicit env file: %v", err)
	}
	t.Setenv("BLOOM_ENV_FILE", explicit)
	t.Chdir(t.TempDir())

	var l loader
	loadDotEnv(&l)

	if got := os.Getenv("BLOOM_S3_SECRET_KEY"); got != "explicit" {
		t.Errorf("BLOOM_S3_SECRET_KEY = %q, want %q", got, "explicit")
	}
}

func TestLoadDotEnvReportsAnUnreadableExplicitPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.env")
	t.Setenv("BLOOM_ENV_FILE", missing)
	t.Chdir(t.TempDir())

	var l loader
	loadDotEnv(&l)

	// An explicit path is a request, and a request that cannot be honoured is a
	// startup failure rather than a silent fall back to development defaults.
	if len(l.errs) == 0 {
		t.Fatal("loadDotEnv accepted a missing BLOOM_ENV_FILE")
	}
	if !strings.Contains(l.errs[0].Error(), "BLOOM_ENV_FILE") {
		t.Errorf("error %q does not name the setting at fault", l.errs[0])
	}
}

func TestLoadDotEnvIsQuietWhenNoFileExists(t *testing.T) {
	t.Chdir(t.TempDir())

	var l loader
	loadDotEnv(&l)

	if len(l.errs) != 0 {
		t.Errorf("a checkout with no .env should be silent, got: %v", l.errs)
	}
}

func TestLoadDotEnvRejectsAMalformedLine(t *testing.T) {
	t.Setenv("BLOOM_S3_SECRET_KEY", "")
	writeEnv(t, "BLOOM_S3_SECRET_KEY=fine\nthis line has no equals sign\n")

	var l loader
	loadDotEnv(&l)

	if len(l.errs) == 0 {
		t.Fatal("loadDotEnv accepted a line that is not a definition")
	}
	if !strings.Contains(l.errs[0].Error(), "KEY=VALUE") {
		t.Errorf("error %q does not say what was expected", l.errs[0])
	}
	// The well-formed line before it still applied: one bad row should not
	// discard the rest of an otherwise valid file.
	if got := os.Getenv("BLOOM_S3_SECRET_KEY"); got != "fine" {
		t.Errorf("BLOOM_S3_SECRET_KEY = %q, want %q", got, "fine")
	}
}

// TestLoadDotEnvSuppliesTheObjectStoreCredentials is the regression test for the
// startup failure this loader exists to prevent: Compose read one secret from
// .env while the server fell back to the `minioadmin` default, and the object
// store answered "Access Denied" after the migrations had already applied.
func TestLoadDotEnvSuppliesTheObjectStoreCredentials(t *testing.T) {
	clearEnv(t)
	writeEnv(t, "BLOOM_S3_ACCESS_KEY=bloomuser\nBLOOM_S3_SECRET_KEY=a-secret-from-the-file\n")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load() with a .env: %v", err)
	}
	if c.S3.AccessKey != "bloomuser" {
		t.Errorf("S3.AccessKey = %q, want %q", c.S3.AccessKey, "bloomuser")
	}
	if c.S3.SecretKey != "a-secret-from-the-file" {
		t.Errorf("S3.SecretKey = %q, want the file's value", c.S3.SecretKey)
	}
}

func TestParseDotEnvLine(t *testing.T) {
	tests := []struct {
		name  string
		line  string
		key   string
		value string
		err   bool
	}{
		{name: "plain", line: "KEY=value", key: "KEY", value: "value"},
		{name: "export prefix", line: "export KEY=value", key: "KEY", value: "value"},
		{name: "leading and trailing space", line: "  KEY = value  ", key: "KEY", value: "value"},
		{name: "empty value", line: "KEY=", key: "KEY", value: ""},
		{name: "double quotes keep hash", line: `KEY="s3cr#et with spaces"`, key: "KEY", value: "s3cr#et with spaces"},
		{name: "single quotes keep hash", line: `KEY='s3cr#et with spaces'`, key: "KEY", value: "s3cr#et with spaces"},
		{name: "double quotes keep equals", line: `KEY="a=b=c"`, key: "KEY", value: "a=b=c"},
		{name: "unquoted trailing comment", line: "KEY=value # why", key: "KEY", value: "value"},
		{name: "unquoted bare hash is a value", line: "KEY=s3cr#et", key: "KEY", value: "s3cr#et"},
		{name: "carriage return", line: "KEY=value\r", key: "KEY", value: "value"},
		{name: "blank", line: "   ", err: false},
		{name: "comment", line: "  # a note", err: false},
		{name: "no equals sign", line: "KEY value", err: true},
		{name: "empty key", line: "=value", err: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			key, value, err := parseDotEnvLine(tc.line)
			if tc.err {
				if err == nil {
					t.Fatalf("parseDotEnvLine(%q) = %q, want an error", tc.line, key)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDotEnvLine(%q): %v", tc.line, err)
			}
			if key != tc.key || value != tc.value {
				t.Errorf("parseDotEnvLine(%q) = %q=%q, want %q=%q", tc.line, key, value, tc.key, tc.value)
			}
		})
	}
}
