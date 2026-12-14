package netguard

import (
	"errors"
	"net/netip"
	"testing"
)

func TestIsPublic(t *testing.T) {
	tests := map[string]bool{
		"93.184.216.34":        true,
		"1.1.1.1":              true,
		"2606:4700:4700::1111": true,
		"127.0.0.1":            false,
		"127.8.8.8":            false,
		"0.0.0.0":              false,
		"10.0.0.1":             false,
		"172.16.0.1":           false,
		"172.31.255.255":       false,
		"172.32.0.1":           true,
		"192.168.1.1":          false,
		"169.254.169.254":      false, // cloud metadata
		"100.64.0.1":           false,
		"198.18.0.1":           false,
		"224.0.0.1":            false,
		"255.255.255.255":      false,
		"::1":                  false,
		"::":                   false,
		"fe80::1":              false,
		"fc00::1":              false,
		"fd12:3456::1":         false,
		"ff02::1":              false,
		"::ffff:127.0.0.1":     false, // IPv4-mapped loopback
		"::ffff:10.0.0.1":      false,
		"::ffff:93.184.216.34": true,
		"64:ff9b::7f00:1":      false, // NAT64 form of 127.0.0.1
		"2002:7f00:1::":        false, // 6to4 form of 127.0.0.1
		"2001:db8::1":          false,
	}
	for input, want := range tests {
		if got := IsPublic(netip.MustParseAddr(input)); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", input, got, want)
		}
	}
	if IsPublic(netip.Addr{}) {
		t.Error("the zero address must not be public")
	}
}

func TestControl(t *testing.T) {
	if err := Control("tcp4", "93.184.216.34:443", nil); err != nil {
		t.Errorf("public address refused: %v", err)
	}
	for _, address := range []string{"127.0.0.1:80", "[::1]:80", "169.254.169.254:80", "10.1.2.3:443", "[::ffff:192.168.0.1]:80"} {
		if err := Control("tcp", address, nil); !errors.Is(err, ErrNotPublic) {
			t.Errorf("Control(%s) = %v, want ErrNotPublic", address, err)
		}
	}
	if err := Control("tcp", "not-an-address", nil); err == nil {
		t.Error("an unparseable address must be refused")
	}
}

func TestCheckURL(t *testing.T) {
	good := []string{
		"https://example.com/post",
		"http://blog.example.co.uk/2024/a-post?x=1#top",
		"https://example.com:443/",
		"  https://example.com/  ",
		"https://93.184.216.34/",
	}
	for _, raw := range good {
		if _, err := CheckURL(raw); err != nil {
			t.Errorf("CheckURL(%q) = %v, want ok", raw, err)
		}
	}

	bad := []string{
		"",
		"example.com/post",
		"ftp://example.com/",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"http://",
		"http://localhost/",
		"http://LOCALHOST./",
		"http://app.localhost/",
		"http://printer.local/",
		"http://metadata.google.internal/",
		"http://postgres/",
		"http://127.0.0.1/",
		"http://[::1]/",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.5/",
		"http://[::ffff:10.0.0.5]/",
		"http://user:pass@example.com/",
		"https://example.com:8443/",
		"https://example.com:22/",
	}
	for _, raw := range bad {
		if _, err := CheckURL(raw); err == nil {
			t.Errorf("CheckURL(%q) succeeded, want an error", raw)
		}
	}
}
