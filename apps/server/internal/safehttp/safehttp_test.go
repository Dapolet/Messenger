package safehttp

// The address rules are the whole package, and they are the part that has to be
// exactly right: every one of these is an address that must never be reachable
// through a URL this server was handed.

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestIsPublicIPRefusesEverythingUnroutable(t *testing.T) {
	for name, addr := range map[string]string{
		"loopback v4":      "127.0.0.1",
		"loopback alt":     "127.53.1.9",
		"private class A":  "10.0.0.1",
		"private class C":  "192.168.1.1",
		"link local":       "169.254.169.254",
		"cloud metadata":   "169.254.169.254",
		"this network":     "0.0.0.0",
		"cgnat":            "100.64.0.1",
		"ietf assignments": "192.0.0.1",
		"benchmarking":     "198.18.0.1",
		"reserved":         "240.0.0.1",
		"broadcast":        "255.255.255.255",
		"multicast":        "224.0.0.1",
		"unspecified":      "0.0.0.0",
		"v6 loopback":      "::1",
		"v6 unique local":  "fc00::1",
		"v6 link local":    "fe80::1",
		"v6 multicast":     "ff02::1",
		// The mapped form is how a naive check is defeated: this string reads
		// like a public v6 address and is a loopback v4 one.
		"v4 mapped loopback": "::ffff:127.0.0.1",
		"v4 mapped private":  "::ffff:10.0.0.1",
	} {
		if IsPublicIP(net.ParseIP(addr)) {
			t.Errorf("IsPublicIP(%s) = true, want false: %s", addr, name)
		}
	}
	if IsPublicIP(nil) {
		t.Error("IsPublicIP(nil) = true, want false")
	}
}

func TestIsPublicIPAcceptsRoutableAddresses(t *testing.T) {
	for _, addr := range []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "2606:4700::1111"} {
		if !IsPublicIP(net.ParseIP(addr)) {
			t.Errorf("IsPublicIP(%s) = false, want true", addr)
		}
	}
}

func TestValidatePublicURLRefusesNonHTTPS(t *testing.T) {
	// http is refused even when the host is a perfectly good public one, because
	// a plaintext redirect can re-point the connection after the check passes.
	for _, raw := range []string{
		"http://example.com/x.gif",
		"file:///etc/passwd",
		"gopher://example.com",
		"ftp://example.com",
		"//example.com/x.gif",
		"example.com/x.gif",
	} {
		if err := ValidatePublicURL(context.Background(), raw); err == nil {
			t.Errorf("ValidatePublicURL(%q) = nil, want a refusal", raw)
		}
	}
}

func TestValidatePublicURLRefusesEmbeddedCredentials(t *testing.T) {
	// A provider response is logged and stored; credentials in a url are a way
	// to get a secret into someone else's log line.
	raw := "https://user:pass@example.com/x.gif"
	err := ValidatePublicURL(context.Background(), raw)
	if err == nil {
		t.Fatal("a url carrying credentials was accepted")
	}
	if !strings.Contains(err.Error(), "credentials") {
		t.Errorf("err = %v, want it to name the credentials", err)
	}
}

func TestValidatePublicURLRefusesPrivateLiterals(t *testing.T) {
	// No DNS lookup happens for a literal, so these resolve instantly and the
	// refusal cannot be a name that happened not to resolve.
	for _, raw := range []string{
		"https://127.0.0.1/x.gif",
		"https://localhost:8080/x.gif",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/x.gif",
		"https://10.0.0.5/internal",
		"https://192.168.0.1/admin",
	} {
		if err := ValidatePublicURL(context.Background(), raw); err == nil {
			t.Errorf("ValidatePublicURL(%q) = nil, want a refusal", raw)
		}
	}
}

func TestValidatePublicURLAcceptsPublicLiterals(t *testing.T) {
	// A literal public address short-circuits the resolver, so this runs without
	// touching DNS and is deterministic.
	for _, raw := range []string{
		"https://1.1.1.1/x.gif",
		"https://93.184.216.34/media/a.gif",
	} {
		if err := ValidatePublicURL(context.Background(), raw); err != nil {
			t.Errorf("ValidatePublicURL(%q) = %v, want nil", raw, err)
		}
	}
}

func TestValidatePublicURLRequiresAHost(t *testing.T) {
	if err := ValidatePublicURL(context.Background(), "https:///x.gif"); err == nil {
		t.Error("a url with no host was accepted")
	}
}
