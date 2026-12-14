package egress

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The test servers listen on loopback, which the proxy refuses by default.
// Tests that need a request to get through name the target "upstream.test"
// and allow that host; the proxy's dialler is pointed at the test server.

func startProxy(t *testing.T, opts Options) *url.URL {
	t.Helper()
	opts.Logger = slog.New(slog.DiscardHandler)
	server := httptest.NewServer(New(opts))
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func clientVia(proxy *url.URL) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxy),
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server certificate
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func get(t *testing.T, client *http.Client, target string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close() //nolint:errcheck // test
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestProxyRefusesPrivateTargets(t *testing.T) {
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("internal secret"))
	}))
	defer secret.Close()
	_, port, _ := net.SplitHostPort(secret.Listener.Addr().String())

	client := clientVia(startProxy(t, Options{}))

	targets := []string{
		"http://127.0.0.1/",
		"http://localhost/",
		"http://[::1]/",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://[::ffff:127.0.0.1]/",
		"https://127.0.0.1/",             // CONNECT
		"https://169.254.169.254/",       // CONNECT
		"http://127.0.0.1:" + port + "/", // a real listener, wrong port
		"http://93.184.216.34:8080/",     // public address, port not allowed
		"https://93.184.216.34:22/",      // CONNECT to a non-web port
	}
	for _, target := range targets {
		code, body := get(t, client, target)
		if strings.Contains(body, "internal secret") {
			t.Fatalf("%s: the proxy returned internal content", target)
		}
		// CONNECT refusals surface in Go's client as an error mentioning the status.
		refused := code == http.StatusForbidden || strings.Contains(body, "Forbidden")
		if !refused {
			t.Errorf("%s: got %d %q, want a 403 refusal", target, code, body)
		}
	}
}

func TestProxyForwardsAllowedHTTP(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Connection") != "" {
			t.Error("hop-by-hop header reached the upstream")
		}
		w.Header().Set("X-Upstream", "yes")
		_, _ = w.Write([]byte("hello " + r.URL.Path + " host=" + r.Host)) //nolint:gosec // test server echoing its request
	}))
	defer upstream.Close()

	proxyURL := allowedProxy(t, upstream)

	code, body := get(t, clientVia(proxyURL), "http://upstream.test/page")
	if code != http.StatusOK || body != "hello /page host=upstream.test" {
		t.Errorf("got %d %q", code, body)
	}
}

func TestProxyTunnelsAllowedHTTPS(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("secure hello"))
	}))
	defer upstream.Close()

	proxyURL := allowedProxy(t, upstream)

	code, body := get(t, clientVia(proxyURL), "https://upstream.test/")
	if code != http.StatusOK || body != "secure hello" {
		t.Errorf("got %d %q", code, body)
	}
}

// A redirect is just another request to the proxy, so a public page cannot
// bounce the browser to a private address.
func TestProxyRefusesRedirectTarget(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer upstream.Close()

	proxyURL := allowedProxy(t, upstream)

	client := clientVia(proxyURL)
	client.CheckRedirect = nil // follow redirects, as a browser would

	code, body := get(t, client, "http://upstream.test/")
	if code != http.StatusForbidden {
		t.Errorf("following the redirect gave %d %q, want 403", code, body)
	}
}

func TestProxyRejectsNonProxyRequests(t *testing.T) {
	proxyURL := startProxy(t, Options{})
	code, _ := get(t, http.DefaultClient, proxyURL.String()+"/healthz")
	if code != http.StatusBadRequest {
		t.Errorf("direct request got %d, want 400", code)
	}
}

// allowedProxy returns a proxy that treats upstream.test as an allowed host
// and connects to target whenever that host is asked for.
func allowedProxy(t *testing.T, target *httptest.Server) *url.URL {
	t.Helper()
	proxy := New(Options{Logger: slog.New(slog.DiscardHandler), AllowHosts: []string{"upstream.test"}})
	proxy.dialAllowed = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, target.Listener.Addr().String())
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
