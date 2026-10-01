// Package safehttp holds the one check that decides whether the server may
// reach, or may hand to a client, a URL that came from outside.
//
// It exists because there is more than one caller and a second copy of this
// logic is a second set of bugs. A bot webhook url and a GIF provider's response
// are different features with the same shape: a URL this server did not choose,
// supplied by a party that is not the user, pointing wherever that party likes.
// Every place that produces such a URL calls in here.
//
// The threat is SSRF. A url aimed at 127.0.0.1 reads state the caller could not
// otherwise read; one aimed at 169.254.169.254 reaches a cloud metadata service
// and returns credentials; file:// and gopher:// turn an HTTP client into a local
// file reader. The defence has to be applied to the *resolved* address rather
// than the literal one, because "a public name that resolves to 169.254.169.254"
// defeats any check that only reads the text.
package safehttp

import (
	"context"
	"fmt"
	"net"
	"net/url"
)

// SchemeHTTPS is the only scheme these callers accept.
//
// Plain http is not merely weaker in transit, it makes the address check
// pointless: the redirect chain and the response body both travel in the clear,
// so an on-path party can redirect a vetted host to a private one after the
// check has already passed. https is the precondition for pinning a host.
const SchemeHTTPS = "https"

// ValidatePublicURL reports whether raw is a URL the server may act on.
//
// It requires https, a real host, no embedded credentials, and a host whose
// every resolved address is public. It answers about the destination; a caller
// that is about to make the connection still has to pin the address it checked,
// because validating a url and then letting a transport resolve the host again
// checks a different lookup than the one used for the connection.
func ValidatePublicURL(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("safehttp: malformed url")
	}
	if u.Scheme != SchemeHTTPS {
		return fmt.Errorf("safehttp: url must be %s", SchemeHTTPS)
	}
	if u.User != nil {
		// Credentials in a url are a way to smuggle a secret into a log line,
		// and a provider response is stored and logged verbatim.
		return fmt.Errorf("safehttp: url must not carry credentials")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("safehttp: url needs a host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !IsPublicIP(ip) {
			return fmt.Errorf("safehttp: url must not point at a private address")
		}
		return nil
	}
	// A name has to resolve, and every answer has to be public. Checking only
	// the literal IP would leave "a public name that resolves to 169.254.169.254"
	// open, which is the shape an SSRF filter is usually defeated with.
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("safehttp: url host does not resolve")
	}
	if len(addrs) == 0 {
		return fmt.Errorf("safehttp: url host does not resolve")
	}
	for _, a := range addrs {
		if !IsPublicIP(a.IP) {
			return fmt.Errorf("safehttp: url host resolves to a non-public address")
		}
	}
	return nil
}

// IsPublicIP reports whether an address is routable on the public internet.
// Everything else — loopback, private, link-local, multicast, unspecified — is
// refused, and so is the IPv4-mapped form of a v6 address, which is how
// "::ffff:127.0.0.1" gets past a naive check.
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// The ranges Go's helpers leave open, each of which is unroutable or
		// reserved and none of which an outbound request has any business
		// reaching:
		// 0.0.0.0/8 (this network), 100.64/10 carrier-grade NAT,
		// 192.0.0.0/24 IETF protocol assignments, 198.18/15 benchmarking, and
		// 240.0.0.0/4 reserved through the broadcast address.
		switch {
		case v4[0] == 0:
			return false
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127:
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0:
			return false
		case v4[0] == 198 && v4[1] >= 18 && v4[1] <= 19:
			return false
		case v4[0] >= 240:
			return false
		}
	}
	// Unique local addresses (fc00::/7). IsPrivate covers fc00::/7 on most
	// Go versions, but the explicit check keeps the intent legible.
	if len(ip) == net.IPv6len && ip[0]&0xfe == 0xfc {
		return false
	}
	return true
}
