package push

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
)

func TestEndpointPolicy(t *testing.T) {
	for _, endpoint := range []string{"http://fcm.googleapis.com/a", "https://127.0.0.1/a", "https://fcm.googleapis.com.evil.test/a", "https://evil.test/a", "https://user@fcm.googleapis.com/a", "https://fcm.googleapis.com:9000/a"} {
		if validateEndpoint(endpoint) == nil {
			t.Errorf("accepted unsafe endpoint %q", endpoint)
		}
	}
	for _, endpoint := range []string{"https://fcm.googleapis.com/a", "https://updates.push.services.mozilla.com/a", "https://web.push.apple.com/a", "https://db5.notify.windows.com/a"} {
		if err := validateEndpoint(endpoint); err != nil {
			t.Errorf("refused service endpoint %q: %v", endpoint, err)
		}
	}
}

func TestPublicDialerRejectsPrivateDNSAnswers(t *testing.T) {
	for _, private := range []string{"127.0.0.1", "10.0.0.1", "169.254.169.254", "::ffff:127.0.0.1"} {
		t.Run(private, func(t *testing.T) {
			dialed := false
			d := publicDialer{
				resolve: func(context.Context, string) ([]net.IPAddr, error) {
					return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP(private)}}, nil
				},
				dial: func(context.Context, string, string) (net.Conn, error) {
					dialed = true
					return nil, errors.New("unexpected dial")
				},
			}
			if _, err := d.DialContext(context.Background(), "tcp", "fcm.googleapis.com:443"); err == nil || dialed {
				t.Fatal("private or mixed DNS answers reached the dialer")
			}
		})
	}
}

func TestPublicDialerPinsOneLookup(t *testing.T) {
	lookups := 0
	var target string
	d := publicDialer{
		resolve: func(context.Context, string) ([]net.IPAddr, error) {
			lookups++
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
		},
		dial: func(_ context.Context, _ string, address string) (net.Conn, error) {
			target = address
			return nil, errors.New("test stops before network")
		},
	}
	_, _ = d.DialContext(context.Background(), "tcp", "fcm.googleapis.com:443")
	if lookups != 1 || target != "8.8.8.8:443" {
		t.Fatalf("lookups=%d target=%q", lookups, target)
	}
}

type redirectTransport struct{ calls int }

func (r *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls++
	return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"http://127.0.0.1/private"}}, Body: http.NoBody, Request: req}, nil
}

func TestPushClientRefusesRedirects(t *testing.T) {
	client := newPushClient()
	transport := &redirectTransport{}
	client.Transport = transport
	resp, err := client.Get("https://fcm.googleapis.com/a")
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil || transport.calls != 1 {
		t.Fatal("push redirect was followed")
	}
}
