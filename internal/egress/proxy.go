// Package egress is a forward proxy that only connects to public internet
// addresses. The capture browser has no other way out, so a page cannot make
// it fetch from the host, the local network or a cloud metadata service.
package egress

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ipedrazas/links.andcake.dev/internal/netguard"
)

// Proxy is an http.Handler that forwards plain HTTP requests and tunnels
// HTTPS (CONNECT) requests.
type Proxy struct {
	logger     *slog.Logger
	allowHosts []string
	guarded    *net.Dialer
	transport  *http.Transport

	// dialAllowed connects to a host on the allow list, skipping the address
	// check. Tests replace it to reach their own servers.
	dialAllowed func(ctx context.Context, network, address string) (net.Conn, error)
}

// Options configures a Proxy.
type Options struct {
	Logger *slog.Logger
	// AllowHosts names hosts that may be reached even though they resolve to
	// private addresses. It exists so tests can capture a fixture site inside
	// Docker; leave it empty in production.
	AllowHosts []string
}

// allowedPorts are the only ports the proxy connects to.
var allowedPorts = []string{"80", "443"}

// New returns a proxy.
func New(opts Options) *Proxy {
	p := &Proxy{
		logger:     opts.Logger,
		allowHosts: opts.AllowHosts,
		guarded:    &net.Dialer{Timeout: 10 * time.Second, Control: netguard.Control},
	}
	p.dialAllowed = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	p.transport = &http.Transport{
		DialContext:           p.dial,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConns:          50,
		// Plain requests are forwarded exactly as asked. In particular the
		// transport must not consult proxy settings from the environment.
		Proxy: nil,
	}
	return p
}

// dial connects to address if policy allows it.
func (p *Proxy) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(allowedPorts, port) {
		return nil, errors.New("port " + port + " is not allowed")
	}
	if slices.Contains(p.allowHosts, strings.ToLower(host)) {
		return p.dialAllowed(ctx, network, address)
	}
	return p.guarded.DialContext(ctx, network, address)
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	p.forward(w, r)
}

// forward handles a plain HTTP request, which arrives with an absolute URL.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request) {
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "this is a proxy; send an absolute http URL", http.StatusBadRequest)
		return
	}

	out := r.Clone(r.Context())
	out.RequestURI = ""
	removeHopHeaders(out.Header)
	if out.URL.Port() == "" {
		out.URL.Host = net.JoinHostPort(out.URL.Hostname(), "80")
	}

	resp, err := p.transport.RoundTrip(out)
	if err != nil {
		p.refuse(w, r.URL.Host, err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // nothing to do if closing the upstream body fails

	removeHopHeaders(resp.Header)
	for name, values := range resp.Header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// tunnel handles CONNECT, used for HTTPS: connect to the target, then copy
// bytes both ways without looking at them.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		p.refuse(w, r.Host, err)
		return
	}
	defer upstream.Close() //nolint:errcheck // closing a finished tunnel

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "tunnelling is not supported", http.StatusInternalServerError)
		return
	}
	client, buffered, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, "could not take over the connection", http.StatusInternalServerError)
		return
	}
	defer client.Close() //nolint:errcheck // closing a finished tunnel

	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = io.Copy(upstream, buffered) // includes anything the client already sent
		closeWrite(upstream)
	})
	wg.Go(func() {
		_, _ = io.Copy(client, upstream)
		closeWrite(client)
	})
	wg.Wait()
}

func (p *Proxy) refuse(w http.ResponseWriter, target string, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, netguard.ErrNotPublic) || strings.Contains(err.Error(), "is not allowed") {
		status = http.StatusForbidden
		p.logger.Warn("refused connection", "target", target, "reason", err.Error())
	}
	http.Error(w, "egress proxy: "+err.Error(), status)
}

func closeWrite(conn net.Conn) {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
	}
}

// hopHeaders apply to one connection and must not be forwarded.
var hopHeaders = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func removeHopHeaders(h http.Header) {
	for _, name := range hopHeaders {
		h.Del(name)
	}
}
