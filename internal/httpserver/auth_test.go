package httpserver

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP(t *testing.T) {
	for name, c := range map[string]struct {
		trust     bool
		remote    string
		forwarded []string
		want      string
	}{
		"direct":                         {false, "203.0.113.7:4321", nil, "203.0.113.7"},
		"direct, header ignored":         {false, "203.0.113.7:4321", []string{"198.51.100.1"}, "203.0.113.7"},
		"direct, IPv6":                   {false, "[2001:db8::1]:4321", nil, "2001:db8::1"},
		"behind our proxy":               {true, "172.18.0.2:4321", []string{"198.51.100.1"}, "198.51.100.1"},
		"client sent its own header":     {true, "172.18.0.2:4321", []string{"10.0.0.1, 198.51.100.1"}, "198.51.100.1"},
		"client sent its own in a line":  {true, "172.18.0.2:4321", []string{"10.0.0.1", "198.51.100.1"}, "198.51.100.1"},
		"behind our proxy, header empty": {true, "172.18.0.2:4321", nil, "172.18.0.2"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), "POST", "/auth/links", nil)
		r.RemoteAddr = c.remote
		for _, value := range c.forwarded {
			r.Header.Add("X-Forwarded-For", value)
		}
		if got := (&App{TrustProxy: c.trust}).clientIP(r); got != c.want {
			t.Errorf("%s: clientIP = %q, want %q", name, got, c.want)
		}
	}
}

func TestSessionCookieName(t *testing.T) {
	if got := (&App{SecureCookies: true}).sessionCookie(); got != "__Host-session" {
		t.Errorf("over HTTPS the cookie is %q", got)
	}
	if got := (&App{}).sessionCookie(); got != "session" {
		t.Errorf("over HTTP the cookie is %q", got)
	}
}
