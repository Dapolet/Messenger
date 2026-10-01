package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// dotEnvName is the conventional per-checkout configuration file.
//
// Docker Compose reads it implicitly from the project directory, so
// `docker compose up` has always honoured it. Nothing else in the repository
// did: the server and both test suites read the process environment directly.
// That left Compose and the server drawing object-store credentials from two
// unrelated sources, and the mismatch surfaced only at boot as "Access
// Denied" -- after migrations had already applied, so it looked like a
// regression in whatever had just been migrated rather than a config problem.
const dotEnvName = ".env"

// LoadEnvFile overlays the checkout's .env onto the process environment and
// reports whether the file was usable, without building a Config.
//
// Load calls the same logic internally. This exists for the integration and e2e
// harnesses, which assemble config values by hand -- they open their own bucket
// with an explicit config.S3 and read BLOOM_DATABASE_URL themselves -- so they
// never reach Load and would otherwise see none of the file. `.env.example`
// promises the file configures the server "and both test suites", and until this
// existed that was only true for the first of the three.
func LoadEnvFile() error {
	var l loader
	loadDotEnv(&l)
	if len(l.errs) > 0 {
		return fmt.Errorf("config: %w", errors.Join(l.errs...))
	}
	return nil
}

// loadDotEnv overlays the checkout's .env onto the process environment.
//
// Two rules make it safe to run unconditionally:
//
//   - It never overwrites a variable that is already set. An explicit export
//     (CI, a one-off override, a secret recovered from a running container)
//     outranks the file, so the file can only ever supply a missing value.
//   - A real environment already set to production ignores the file entirely.
//     validateProduction is the fail-closed gate for a deployment, and it would
//     be incoherent for a stray file beside the binary to repoint the database
//     underneath it. A file that declares production itself is still honoured,
//     because that is how an operator opts in from a checkout.
func loadDotEnv(l *loader) {
	if os.Getenv("BLOOM_APP_ENV") == "production" {
		return
	}
	path := dotEnvPath()
	if path == "" {
		return
	}
	applyDotEnv(l, path)
}

// dotEnvPath locates the file. BLOOM_ENV_FILE wins when set; otherwise the
// search walks up from the working directory, because `dev:server` runs
// `go run` from apps/server while the file lives at the checkout root.
func dotEnvPath() string {
	if p := os.Getenv("BLOOM_ENV_FILE"); p != "" {
		return p
	}
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(dir, dotEnvName)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// applyDotEnv reads KEY=VALUE pairs into the environment.
//
// A malformed line is an error rather than a skipped row. The file is the
// operator's declaration of intent, and quietly dropping one key would start a
// server that believed the rest of the file was complete -- with the missing
// key silently at its development default, which is the exact class of
// surprise this file is meant to remove.
func applyDotEnv(l *loader, path string) {
	f, err := os.Open(path)
	if err != nil {
		l.fail("BLOOM_ENV_FILE %s: %v", path, err)
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		key, value, err := parseDotEnvLine(sc.Text())
		if err != nil {
			l.fail("%s:%d: %v", path, n, err)
			continue
		}
		if key == "" {
			continue // blank line or comment
		}
		if os.Getenv(key) != "" {
			continue // the real environment outranks the file
		}
		if err := os.Setenv(key, value); err != nil {
			l.fail("%s:%d: %v", path, n, err)
		}
	}
	if err := sc.Err(); err != nil {
		l.fail("%s: %v", path, err)
	}
}

var errNotADefinition = errors.New("expected KEY=VALUE")

// parseDotEnvLine returns an empty key and a nil error for a blank line or a
// comment, which are the two things in a .env that are not definitions.
//
// Quoting is honoured rather than stripped-and-guessed, because the values that
// matter most here are secrets: a password containing '#' or a space must
// survive the round trip byte for byte. Unquoted values still tolerate a
// trailing comment, so the file can be annotated.
func parseDotEnvLine(raw string) (string, string, error) {
	line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", nil
	}
	line = strings.TrimSpace(strings.TrimPrefix(line, "export "))

	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return "", "", errNotADefinition
	}
	key := strings.TrimSpace(line[:eq])
	if key == "" {
		return "", "", errNotADefinition
	}
	value := strings.TrimSpace(line[eq+1:])

	switch {
	case strings.HasPrefix(value, `"`), strings.HasPrefix(value, `'`):
		quote := value[0]
		rest := value[1:]
		if end := strings.IndexByte(rest, quote); end >= 0 {
			return key, rest[:end], nil
		}
		// Unterminated quote: take the rest of the line rather than the empty
		// string, so the operator sees a too-short secret and not a missing one.
		return key, strings.TrimRight(rest, string(quote)), nil
	default:
		// A '#' only starts a comment when whitespace precedes it, so a bare
		// '#' inside an unquoted value stays part of the value.
		if i := strings.Index(value, " #"); i >= 0 {
			value = value[:i]
		}
		return key, strings.TrimRight(value, " \t"), nil
	}
}
