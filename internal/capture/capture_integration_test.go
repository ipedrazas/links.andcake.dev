//go:build integration

package capture

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// chromeImage is the browser tests run against. Keep it in step with
// compose.yaml.
const chromeImage = "chromedp/headless-shell:stable"

const fixturePage = `<!DOCTYPE html>
<html><head>
<title>Fixture post</title>
<meta http-equiv="refresh" content="999;url=/elsewhere">
<link rel="stylesheet" href="/main.css">
<link rel="preload" href="/app.js" as="script">
<style>.inline { background: url(/pixel.png) }</style>
<script>
  // A rule that exists only in the CSSOM, as CSS-in-JS libraries produce.
  const style = document.createElement("style");
  document.head.append(style);
  style.sheet.insertRule("#heading { color: rgb(1, 2, 3) }");
</script>
<script src="/app.js"></script>
</head><body onload="window.loaded = true">
<h1 id="heading">Frozen heading</h1>
<p class="inline">Body text survives.</p>
<a href="javascript:void(0)">script link</a>
<a id="relative" href="/other">relative link</a>
<img id="eager" src="/pixel.png" srcset="/pixel.png 1x, /pixel-2x.png 2x" onerror="window.failed = true">
<div style="height: 4000px"></div>
<img id="lazy" loading="lazy" src="/lazy.png" width="10" height="10">
<iframe src="/frame"></iframe>
<div id="dynamic"></div>
<script>document.getElementById("dynamic").textContent = "Rendered by script";</script>
</body></html>`

// listen opens a port on this machine before the browser container starts,
// because the container must be told which host ports it may reach.
func listen(t *testing.T) (net.Listener, int) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener, listener.Addr().(*net.TCPAddr).Port
}

func serve(t *testing.T, listener net.Listener, handler http.Handler) {
	t.Helper()
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go server.Serve(listener) //nolint:errcheck // ends when the test closes the server
	t.Cleanup(func() { _ = server.Close() })
}

func fixtureSite() http.Handler {
	mux := http.NewServeMux()
	static := func(path, contentType, body string) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = w.Write([]byte(body))
		})
	}
	static("/{$}", "text/html; charset=utf-8", fixturePage)
	static("/main.css", "text/css", `@import "/more.css"; body { font-family: sans-serif }`)
	static("/more.css", "text/css", `h1 { background: url("pixel.png") }`)
	static("/app.js", "text/javascript", `document.documentElement.dataset.ran = "yes";`)
	static("/pixel.png", "image/png", string(onePixelPNG))
	static("/pixel-2x.png", "image/png", string(onePixelPNG))
	static("/lazy.png", "image/png", string(onePixelPNG)+"lazy") // distinct bytes, so a distinct asset
	static("/frame", "text/html", "<p>framed</p>")
	return mux
}

func startChrome(t *testing.T, hostPorts ...int) *Browser {
	t.Helper()
	ctx := context.Background()

	container, err := testcontainers.Run(ctx, chromeImage,
		testcontainers.WithExposedPorts("9222/tcp"),
		testcontainers.WithHostPortAccess(hostPorts...),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/json/version").WithPort("9222/tcp")),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start chrome container: %v", err)
	}
	endpoint, err := container.PortEndpoint(ctx, "9222/tcp", "ws")
	if err != nil {
		t.Fatalf("get chrome endpoint: %v", err)
	}

	browser := Connect(ctx, endpoint)
	t.Cleanup(browser.Close)

	// The fixture site is named as the container sees it. Asset downloads run
	// in this process, where that name does not resolve, so send them to
	// loopback instead.
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	browser.HTTPClient = &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				_, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
			},
		},
	}
	return browser
}

func TestCaptureFreezesAPage(t *testing.T) {
	siteListener, sitePort := listen(t)
	snapListener, snapPort := listen(t)
	browser := startChrome(t, sitePort, snapPort)

	serve(t, siteListener, fixtureSite())
	site := fmt.Sprintf("http://%s:%d", testcontainers.HostInternal, sitePort)

	snapshot, err := browser.Capture(t.Context(), site+"/", Options{Screenshots: true})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}

	t.Run("live page was measured before freezing", func(t *testing.T) {
		if snapshot.Title != "Fixture post" {
			t.Errorf("title = %q", snapshot.Title)
		}
		if snapshot.Live.Scripts == 0 || snapshot.Live.Frames != 1 || snapshot.Live.Images != 2 {
			t.Errorf("live metrics = %+v, want scripts, one frame and two images", snapshot.Live)
		}
		if len(snapshot.LiveShots.Top) == 0 {
			t.Error("no screenshot of the live page")
		}
	})

	t.Run("document is clean", func(t *testing.T) {
		doc := string(snapshot.HTML)
		for _, banned := range []string{"<script", "javascript:", "onload", "onerror", "<iframe", "http-equiv", "srcset", "app.js", site + "/pixel"} {
			if strings.Contains(doc, banned) {
				t.Errorf("snapshot contains %q", banned)
			}
		}
		for _, kept := range []string{
			"Rendered by script",        // content written by a script before capture
			"rgb(1, 2, 3)",              // rule that lived only in the CSSOM
			`href="` + site + `/other"`, // links lead back to the original site
		} {
			if !strings.Contains(doc, kept) {
				t.Errorf("snapshot lost %q", kept)
			}
		}
	})

	t.Run("assets are captured once each", func(t *testing.T) {
		// main.css, more.css, pixel.png and lazy.png. pixel-2x.png has the same
		// bytes as pixel.png and the browser never chose it.
		if len(snapshot.Assets) != 4 {
			t.Errorf("captured %d assets, want 4", len(snapshot.Assets))
		}
		if len(snapshot.Failures) != 0 {
			t.Errorf("failures = %+v, want none", snapshot.Failures)
		}
	})

	dir := t.TempDir()
	if err := snapshot.Write(dir); err != nil {
		t.Fatalf("Write: %v", err)
	}
	serve(t, snapListener, http.FileServer(http.Dir(dir)))
	snapURL := fmt.Sprintf("http://%s:%d/index.html", testcontainers.HostInternal, snapPort)

	check, err := browser.Verify(t.Context(), snapURL, Options{})
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}

	t.Run("snapshot renders without scripts or network", func(t *testing.T) {
		if check.Scripts != 0 || check.Handlers != 0 || check.Frames != 0 {
			t.Errorf("scripts %d, handlers %d, frames %d; want all zero", check.Scripts, check.Handlers, check.Frames)
		}
		if len(check.ExternalRequests) != 0 {
			t.Errorf("snapshot made external requests: %v", check.ExternalRequests)
		}
		if check.Images != 2 || check.BrokenImages != 0 {
			t.Errorf("images %d, broken %d; want 2 and 0", check.Images, check.BrokenImages)
		}
		if coverage := TextCoverage(snapshot.Live.Text, check.Text); coverage != 1 {
			t.Errorf("text coverage = %v, want 1\nlive: %q\nsnapshot: %q", coverage, snapshot.Live.Text, check.Text)
		}
	})

	t.Run("files are on disk", func(t *testing.T) {
		for _, name := range []string{"index.html", "manifest.json", "live-top.jpg"} {
			if _, err := os.Stat(dir + "/" + name); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}

func TestCaptureRejectsNonHTTPURLs(t *testing.T) {
	browser := Connect(t.Context(), "ws://127.0.0.1:1") // never dialled
	defer browser.Close()
	for _, bad := range []string{"file:///etc/passwd", "javascript:alert(1)", "chrome://version", "not a url", "http://"} {
		if _, err := browser.Capture(t.Context(), bad, Options{}); err == nil {
			t.Errorf("Capture(%q) succeeded, want an error", bad)
		}
	}
}
