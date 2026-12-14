// Package netguard decides which network addresses the capture pipeline may
// reach. Captures fetch URLs chosen by strangers, so anything that is not a
// public internet address is refused.
package netguard

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
)

// ErrNotPublic is returned for addresses that are not on the public internet.
var ErrNotPublic = errors.New("address is not on the public internet")

// blocked lists ranges that are not caught by the netip helpers below.
var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, includes broadcast
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64: embeds an IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4: embeds an IPv4 address
	netip.MustParsePrefix("2001::/32"),       // Teredo: embeds an IPv4 address
}

// IsPublic reports whether addr is a public internet address.
func IsPublic(addr netip.Addr) bool {
	addr = addr.Unmap() // treat ::ffff:10.0.0.1 as 10.0.0.1
	if !addr.IsValid() ||
		addr.IsUnspecified() ||
		addr.IsLoopback() ||
		addr.IsPrivate() || // 10/8, 172.16/12, 192.168/16, fc00::/7
		addr.IsLinkLocalUnicast() || // 169.254/16 (cloud metadata), fe80::/10
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() {
		return false
	}
	for _, prefix := range blocked {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// Control is a net.Dialer Control function that refuses connections to
// non-public addresses. It runs after name resolution, on the address that is
// actually being connected to, so a hostname that resolves to a private
// address (or changes its answer between lookups) is caught too.
func Control(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("parse %q: %w", address, err)
	}
	if !IsPublic(addrPort.Addr()) {
		return fmt.Errorf("%s: %w", addrPort.Addr(), ErrNotPublic)
	}
	return nil
}

// CheckURL does a first, cheap check of a URL someone asked us to capture:
// http or https, a real host, no credentials, and not obviously local. It is
// a courtesy that gives a clear error early. The egress proxy is what
// enforces the rule, because only it sees the addresses names resolve to.
func CheckURL(raw string) (*url.URL, error) {
	if len(raw) > 2000 {
		return nil, errors.New("the URL is too long")
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("that does not look like a URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("the URL must start with http:// or https://")
	}
	if u.User != nil {
		return nil, errors.New("the URL must not contain a username or password")
	}
	host := u.Hostname()
	if host == "" {
		return nil, errors.New("the URL has no host")
	}
	if port := u.Port(); port != "" && port != "80" && port != "443" {
		return nil, errors.New("only the standard web ports are supported")
	}

	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") ||
		!strings.Contains(lower, ".") && net.ParseIP(lower) == nil {
		return nil, errors.New("the URL must be a public web address")
	}
	if addr, err := netip.ParseAddr(lower); err == nil && !IsPublic(addr) {
		return nil, errors.New("the URL must be a public web address")
	}
	return u, nil
}
