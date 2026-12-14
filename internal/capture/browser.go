// Package capture turns a live web page into a frozen, script-free snapshot:
// one HTML document plus content-hashed assets.
package capture

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	cdpio "github.com/chromedp/cdproto/io"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

var (
	//go:embed prepare.js
	prepareJS string
	//go:embed metrics.js
	metricsJS string
	//go:embed scroll.js
	scrollJS string
)

// Wait strategy. See docs/spikes/capture-spike.md for how these were chosen.
const (
	tabTimeout       = 90 * time.Second // everything done in one tab
	navigateTimeout  = 30 * time.Second
	firstIdleTimeout = 10 * time.Second
	finalIdleTimeout = 6 * time.Second
	botCheckTimeout  = 20 * time.Second // how long to wait for a bot check to pass
	idleQuiet        = 500 * time.Millisecond
	viewportWidth    = 1280
	viewportHeight   = 1600
)

// Browser is a connection to a running Chrome.
type Browser struct {
	allocCtx context.Context
	cancel   context.CancelFunc
}

// Connect attaches to a Chrome that exposes the DevTools protocol at rawURL,
// for example ws://127.0.0.1:9222 or ws://chrome:9222.
func Connect(ctx context.Context, rawURL string) (*Browser, error) {
	resolved, err := resolveHost(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	allocCtx, cancel := remote.NewAllocator(ctx, resolved)
	return &Browser{allocCtx: allocCtx, cancel: cancel}, nil
}

// resolveHost replaces a hostname in a DevTools URL with its IP address.
// Chrome refuses DevTools requests whose Host header is a name other than
// localhost, which is what a Docker service name would be.
func resolveHost(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse browser URL: %w", err)
	}
	host := u.Hostname()
	if host == "localhost" || net.ParseIP(host) != nil {
		return rawURL, nil
	}
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return "", fmt.Errorf("resolve browser host %q: %w", host, err)
	}
	u.Host = net.JoinHostPort(addrs[0], u.Port())
	return u.String(), nil
}

// Close releases the connection.
func (b *Browser) Close() { b.cancel() }

// Metrics describes a rendered page.
type Metrics struct {
	Images       int    `json:"images"`
	BrokenImages int    `json:"broken_images"`
	FontsLoaded  int    `json:"fonts_loaded"`
	FontsFailed  int    `json:"fonts_failed"`
	Scripts      int    `json:"scripts"`
	Handlers     int    `json:"handlers"`
	Frames       int    `json:"frames"`
	Height       int    `json:"height"`
	Text         string `json:"-"`
}

// Shots holds JPEG screenshots of a page: the top of it, and a viewport about
// a third of the way down.
type Shots struct {
	Top    []byte
	Middle []byte
}

// tab is one browser tab with request tracking switched on.
type tab struct {
	ctx     context.Context
	cancel  context.CancelFunc
	frameID cdp.FrameID
	status  int // HTTP status of the main document, 0 if unknown

	mu       sync.Mutex
	inflight map[network.RequestID]struct{}
	last     time.Time
	requests []string
}

func (b *Browser) newTab() (*tab, error) {
	tabCtx, closeTab := chromedp.NewContext(b.allocCtx)
	// A page can navigate away or open a dialog while we wait on it, which
	// would otherwise leave a call into the page waiting for ever.
	ctx, stopTimer := context.WithTimeout(tabCtx, tabTimeout)
	cancel := func() {
		stopTimer()
		closeTab()
	}
	t := &tab{ctx: ctx, cancel: cancel, inflight: map[network.RequestID]struct{}{}, last: time.Now()}

	fail := func(err error) (*tab, error) {
		cancel()
		return nil, fmt.Errorf("open tab: %w", err)
	}

	err := chromedp.Listen(ctx, func(ev any) {
		t.mu.Lock()
		defer t.mu.Unlock()
		switch ev := ev.(type) {
		case *network.EventRequestWillBeSent:
			if strings.HasPrefix(ev.Request.URL, "data:") || strings.HasPrefix(ev.Request.URL, "blob:") {
				return
			}
			t.inflight[ev.RequestID] = struct{}{}
			t.requests = append(t.requests, ev.Request.URL)
			t.last = time.Now()
		case *network.EventLoadingFinished:
			delete(t.inflight, ev.RequestID)
			t.last = time.Now()
		case *network.EventLoadingFailed:
			delete(t.inflight, ev.RequestID)
			t.last = time.Now()
		}
	})
	if err != nil {
		return fail(err)
	}

	if _, err := chromedp.Call(ctx, network.Enable, network.EnableParams{}); err != nil {
		return fail(err)
	}
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(viewportWidth, viewportHeight)); err != nil {
		return fail(err)
	}
	return t, nil
}

func (t *tab) close() { t.cancel() }

// requestURLs returns every URL the tab has requested so far.
func (t *tab) requestURLs() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.requests...)
}

// waitIdle returns once no request has started or finished for idleQuiet, or
// when limit has passed. Pages that never go quiet are normal, so running out
// of time is not an error.
func (t *tab) waitIdle(limit time.Duration) (settled bool) {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		t.mu.Lock()
		quiet := len(t.inflight) == 0 && time.Since(t.last) >= idleQuiet
		t.mu.Unlock()
		if quiet {
			return true
		}
		select {
		case <-t.ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false
}

// settle loads url and waits until the page has rendered: load event, network
// quiet, a scroll through the page to trigger lazy loading, quiet again, and
// fonts ready. It returns notes about anything that timed out.
func (t *tab) settle(url string) (warnings []string, err error) {
	navCtx, cancel := context.WithTimeout(t.ctx, navigateTimeout)
	defer cancel()
	resp, err := chromedp.Run(navCtx, chromedp.NavigateResponse(url))
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) || t.ctx.Err() != nil {
			return nil, fmt.Errorf("navigate: %w", err)
		}
		warnings = append(warnings, "load event did not fire within "+navigateTimeout.String())
	}
	if resp != nil {
		t.status = int(resp.Status)
	}

	warnings = append(warnings, t.render()...)

	blocked, more := t.waitOutBotCheck()
	warnings = append(warnings, more...)
	if blocked {
		warnings = append(warnings, "the site served a bot check instead of the page")
	}
	return warnings, nil
}

// render waits for the page in the tab to finish drawing: network quiet, a
// scroll through the page to trigger lazy loading, quiet again, fonts ready.
func (t *tab) render() (warnings []string) {
	if !t.waitIdle(firstIdleTimeout) {
		warnings = append(warnings, "network still busy after first wait")
	}
	// If the page navigates away mid-scroll the call never returns, so bound it.
	scrollCtx, cancelScroll := context.WithTimeout(t.ctx, 12*time.Second)
	defer cancelScroll()
	if _, err := eval[bool](scrollCtx, scrollJS); err != nil {
		warnings = append(warnings, "could not scroll the page: "+err.Error())
	}
	if !t.waitIdle(finalIdleTimeout) {
		warnings = append(warnings, "network still busy after scrolling")
	}

	fontsCtx, cancelFonts := context.WithTimeout(t.ctx, 3*time.Second)
	defer cancelFonts()
	if _, err := eval[bool](fontsCtx, "document.fonts.ready.then(() => true)"); err != nil {
		warnings = append(warnings, "fonts were not ready in time")
	}
	return warnings
}

// waitOutBotCheck handles sites that first show a "checking your browser"
// page and then load the real one by themselves. It waits for that to happen
// and lets the real page render. It reports whether the page is still a bot
// check afterwards.
func (t *tab) waitOutBotCheck() (blocked bool, warnings []string) {
	title, _ := eval[string](t.ctx, "document.title")
	if !looksBlocked(title) {
		return false, nil
	}

	deadline := time.Now().Add(botCheckTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-t.ctx.Done():
			return true, nil
		case <-time.After(500 * time.Millisecond):
		}
		// The page may be mid-navigation, so a failed read just means "not yet".
		title, err := eval[string](t.ctx, "document.title")
		if err != nil || title == "" || looksBlocked(title) {
			continue
		}
		warnings = append(warnings, "waited for a bot check to pass")
		t.status = 0 // the error status belonged to the check, not to this page
		return false, append(warnings, t.render()...)
	}
	return true, nil
}

// eval runs a JavaScript expression in the page, awaits it if it is a
// promise, and decodes the result.
func eval[T any](ctx context.Context, js string) (T, error) {
	return chromedp.Run(ctx, chromedp.Evaluate[T](js, chromedp.EvalAwaitPromise))
}

func (t *tab) metrics() (Metrics, error) {
	type result struct {
		Images       int    `json:"images"`
		BrokenImages int    `json:"brokenImages"`
		FontsLoaded  int    `json:"fontsLoaded"`
		FontsFailed  int    `json:"fontsFailed"`
		Scripts      int    `json:"scripts"`
		Handlers     int    `json:"handlers"`
		Frames       int    `json:"frames"`
		Height       int    `json:"height"`
		Text         string `json:"text"`
	}
	raw, err := eval[result](t.ctx, metricsJS)
	if err != nil {
		return Metrics{}, fmt.Errorf("measure page: %w", err)
	}
	return Metrics(raw), nil
}

func (t *tab) shots() (Shots, error) {
	quality := int64(70)
	shoot := func(scrollTo string) ([]byte, error) {
		if _, err := eval[bool](t.ctx, "window.scrollTo(0, "+scrollTo+"), true"); err != nil {
			return nil, err
		}
		time.Sleep(300 * time.Millisecond)
		res, err := chromedp.Call(t.ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{
			Format:  page.CaptureScreenshotFormatJpeg,
			Quality: &quality,
		})
		if err != nil {
			return nil, err
		}
		return res.Data, nil
	}

	var shots Shots
	var err error
	if shots.Top, err = shoot("0"); err != nil {
		return Shots{}, fmt.Errorf("take screenshot: %w", err)
	}
	if shots.Middle, err = shoot("Math.floor(Math.max(document.documentElement.scrollHeight, document.body.scrollHeight) / 3)"); err != nil {
		return Shots{}, fmt.Errorf("take screenshot: %w", err)
	}
	if _, err := eval[bool](t.ctx, "window.scrollTo(0, 0), true"); err != nil {
		return Shots{}, fmt.Errorf("scroll back: %w", err)
	}
	return shots, nil
}

// serialized is what prepare.js returns.
type serialized struct {
	BaseURI     string `json:"baseURI"`
	FinalURL    string `json:"finalURL"`
	Title       string `json:"title"`
	HTML        string `json:"html"`
	ShadowRoots int    `json:"shadowRoots"`
}

func (t *tab) serialize() (serialized, error) {
	s, err := eval[serialized](t.ctx, prepareJS)
	if err != nil {
		return serialized{}, fmt.Errorf("serialise page: %w", err)
	}
	return s, nil
}

// download fetches a URL through the browser, so it travels the same network
// path as the page itself (and through the same egress proxy), with the
// browser's cookies and headers.
func (t *tab) download(ctx context.Context, rawURL string) ([]byte, string, error) {
	// The tab's context carries the browser session; ctx carries the caller's
	// deadline. Honour whichever ends first.
	callCtx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	res, err := chromedp.Call(callCtx, network.LoadNetworkResource, network.LoadNetworkResourceParams{
		FrameID: t.frameID,
		URL:     rawURL,
		Options: &network.LoadNetworkResourceOptions{IncludeCredentials: true},
	})
	if err != nil {
		return nil, "", err
	}
	resource := res.Resource
	if resource == nil {
		return nil, "", errors.New("browser returned no resource")
	}
	if !resource.Success {
		if resource.HTTPStatusCode != 0 {
			return nil, "", fmt.Errorf("status %d", int(resource.HTTPStatusCode))
		}
		return nil, "", fmt.Errorf("network error %s", resource.NetErrorName)
	}
	defer chromedp.Call(callCtx, cdpio.Close, cdpio.CloseParams{Handle: resource.Stream}) //nolint:errcheck // best effort

	var data []byte
	for {
		chunk, err := chromedp.Call(callCtx, cdpio.Read, cdpio.ReadParams{Handle: resource.Stream, Size: 1 << 20})
		if err != nil {
			return nil, "", fmt.Errorf("read response: %w", err)
		}
		data = append(data, chunk.Data...)
		if len(data) > maxAssetBytes {
			return nil, "", errors.New("asset too large")
		}
		if chunk.EOF {
			break
		}
	}

	contentType := ""
	for name, value := range resource.Headers {
		if strings.EqualFold(name, "content-type") {
			contentType, _ = value.(string)
		}
	}
	return data, contentType, nil
}

// useMainFrame records which frame downloads are made on behalf of.
func (t *tab) useMainFrame() error {
	tree, err := chromedp.Call(t.ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return fmt.Errorf("get frame tree: %w", err)
	}
	t.frameID = tree.FrameTree.Frame.ID
	return nil
}
