package push

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"bloom/server/internal/safehttp"
)

var ErrEndpoint = errors.New("push: unsupported or unsafe endpoint")

// Browser push services are the only allowed outbound destinations. Validate
// again at delivery so legacy subscription rows cannot bypass this policy.
func validateEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" ||
		(u.Port() != "" && u.Port() != "443") {
		return ErrEndpoint
	}
	host := strings.ToLower(u.Hostname())
	if host == "fcm.googleapis.com" || host == "updates.push.services.mozilla.com" ||
		host == "web.push.apple.com" || strings.HasSuffix(host, ".notify.windows.com") {
		return nil
	}
	return ErrEndpoint
}

type publicDialer struct {
	resolve func(context.Context, string) ([]net.IPAddr, error)
	dial    func(context.Context, string, string) (net.Conn, error)
}

func (d publicDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	resolve := d.resolve
	if resolve == nil {
		resolve = net.DefaultResolver.LookupIPAddr
	}
	ips, err := resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, ErrEndpoint
	}
	for _, ip := range ips {
		if !safehttp.IsPublicIP(ip.IP) {
			return nil, ErrEndpoint
		}
	}
	dial := d.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	for _, ip := range ips {
		conn, dialErr := dial(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		err = dialErr
	}
	return nil, fmt.Errorf("push dial: %w", err)
}

func newPushClient() *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		// Resolve once and dial the validated address directly. TLS still verifies
		// the original service hostname; environment proxies cannot bypass pinning.
		Transport: &http.Transport{
			DialContext:         (publicDialer{}).DialContext,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns:        32, MaxIdleConnsPerHost: 16, IdleConnTimeout: 30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrEndpoint },
	}
}
