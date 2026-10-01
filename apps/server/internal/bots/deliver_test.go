package bots

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestIsPublicIPRefusesEveryUnroutableRange(t *testing.T) {
	// Each case is a range that net.IP's own helpers do not classify as private,
	// and which an SSRF filter is expected to refuse anyway. The list is
	// deliberately written out rather than derived, because the whole failure
	// mode is a range nobody thought to enumerate.
	cases := []struct {
		ip   string
		note string
	}{
		{"127.0.0.1", "loopback"},
		{"::1", "loopback v6"},
		{"10.0.0.5", "rfc1918"},
		{"172.16.0.1", "rfc1918"},
		{"192.168.1.1", "rfc1918"},
		{"169.254.169.254", "link-local metadata service"},
		{"100.64.0.1", "carrier-grade nat"},
		{"0.0.0.0", "this network"},
		{"0.1.2.3", "0.0.0.0/8"},
		{"192.0.0.1", "ietf protocol assignments"},
		{"198.18.0.1", "benchmarking"},
		{"198.19.255.254", "benchmarking"},
		{"240.0.0.1", "reserved"},
		{"255.255.255.255", "broadcast"},
		{"224.0.0.1", "multicast"},
		{"fc00::1", "unique local v6"},
		{"fd12:3456::1", "unique local v6"},
		{"fe80::1", "link-local v6"},
		{"::ffff:127.0.0.1", "v4-mapped loopback"},
		{"::ffff:169.254.169.254", "v4-mapped metadata service"},
	}
	for _, c := range cases {
		ip := net.ParseIP(c.ip)
		if ip == nil {
			t.Fatalf("test case %q is not an IP", c.ip)
		}
		if isPublicIP(ip) {
			t.Errorf("isPublicIP(%s) = true, want false (%s)", c.ip, c.note)
		}
	}

	for _, ip := range []string{"1.1.1.1", "8.8.8.8", "2606:4700::1111"} {
		if !isPublicIP(net.ParseIP(ip)) {
			t.Errorf("isPublicIP(%s) = false, want true", ip)
		}
	}
}

func TestValidateWebhookURLRefusesAnythingButAPublicHTTPSEndpoint(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"plain http", "http://bot.example/hook"},
		{"credentials in the url", "https://user:pass@bot.example/hook"},
		{"no host", "https:///hook"},
		{"loopback literal", "https://127.0.0.1:9000/hook"},
		{"metadata service literal", "https://169.254.169.254/latest/meta-data/"},
		{"v4-mapped loopback literal", "https://[::ffff:127.0.0.1]/hook"},
		{"private literal", "https://10.0.0.5/hook"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateWebhookURL(context.Background(), c.url)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("validateWebhookURL(%q) = %v, want ErrInvalid", c.url, err)
			}
		})
	}
}

// TestWebhookDialerRefusesAPrivateAnswer is the DNS-rebinding defence.
//
// The name passes the same check that validation performs, and then answers
// differently when the connection is made. Only the dial-time answer decides
// where the socket goes, so that is the answer that has to be checked, and this
// test is what stops the two from drifting apart again.
func TestWebhookDialerRefusesAPrivateAnswer(t *testing.T) {
	tr := &webhookTransport{
		dialer: net.Dialer{Timeout: 10 * time.Millisecond},
		resolve: func(context.Context, string) ([]net.IP, error) {
			// A public answer at validation time, a private one here.
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		},
	}
	conn, err := tr.DialContext(context.Background(), "tcp", "bot.example:443")
	if err == nil {
		_ = conn.Close()
		t.Fatal("dial to a private answer succeeded, want refusal")
	}
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

// TestWebhookDialerRefusesAPrivateLiteral covers the same enforcement for a url
// whose host is already an address, so there is no resolver involved to lie to.
func TestWebhookDialerRefusesAPrivateLiteral(t *testing.T) {
	tr := &webhookTransport{dialer: net.Dialer{Timeout: 10 * time.Millisecond}}
	for _, addr := range []string{"127.0.0.1:443", "169.254.169.254:80", "[::1]:443"} {
		conn, err := tr.DialContext(context.Background(), "tcp", addr)
		if err == nil {
			_ = conn.Close()
			t.Errorf("dial to %s succeeded, want refusal", addr)
		}
	}
}

func TestWebhookClientRefusesRedirects(t *testing.T) {
	// A redirect target is a second url that no check ever validated, so the
	// policy is that a webhook endpoint has to be the endpoint.
	if err := newWebhookClient().CheckRedirect(nil, nil); err == nil {
		t.Fatal("CheckRedirect returned nil, want a refusal")
	}
}

func TestWebhookClientDoesNotHonourProxyEnvironment(t *testing.T) {
	// A proxy would move the connection to a host that no address check sees,
	// which undoes the pinning the dialer exists to provide.
	tr, ok := newWebhookClient().Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T, want *http.Transport", newWebhookClient().Transport)
	}
	if tr.Proxy != nil {
		t.Error("transport has a proxy function, want nil")
	}
}
