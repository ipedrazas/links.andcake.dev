//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

// openTab opens a tab in the test browser. That browser runs inside Docker,
// so it is given addresses by service name.
func openTab(t *testing.T) context.Context {
	t.Helper()
	alloc, cancelAlloc := remote.NewAllocator(context.Background(), env(t, "BROWSER_URL"))
	t.Cleanup(cancelAlloc)
	tab, cancelTab := chromedp.NewContext(alloc)
	t.Cleanup(cancelTab)
	ctx, cancel := context.WithTimeout(tab, 90*time.Second)
	t.Cleanup(cancel)
	owner, _ := team(t)
	(&browserTab{ctx: ctx}).signIn(t, owner)
	return ctx
}

// waitFor polls a JavaScript condition in the page until it is true.
func waitFor(t *testing.T, ctx context.Context, what, condition string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		// The page reloads itself when the capture finishes, so a failed
		// evaluation just means "ask again".
		if ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](condition)); err == nil && ok {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	html, _ := chromedp.Run(ctx, chromedp.Evaluate[string]("document.documentElement.outerHTML"))
	t.Fatalf("timed out waiting for %s. Page:\n%s", what, html)
}

// A person submits a URL, watches the capture finish and sees the page. This
// is the only test that proves the pieces work together in a browser: the
// sandboxed frame, the content security policies of both origins, our script
// running inside the frame and its messages reaching the review screen.
func TestReviewScreenInABrowser(t *testing.T) {
	reviewID := createReview(t, fixtureURL)
	ctx := openTab(t)

	// Open the review straight away, while the capture is still running.
	if err := chromedp.Do(ctx, chromedp.Navigate(appOriginInDocker+"/reviews/"+reviewID)); err != nil {
		t.Fatalf("open review: %v", err)
	}

	waitFor(t, ctx, "the page to show the snapshot once captured",
		`document.querySelector("iframe#snapshot") !== null`)

	// The fixture page is over 3000px tall. The frame starts at the height of
	// the window and only grows when our script, running inside the sandbox,
	// reports the page's real height.
	waitFor(t, ctx, "the frame to be sized by the script inside it",
		`(() => {
			const frame = document.querySelector("iframe#snapshot");
			return frame.dataset.sized === "true" && frame.getBoundingClientRect().height > 3000;
		})()`)

	check := func(what, expression string) {
		t.Helper()
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expression))
		if err != nil || !ok {
			t.Errorf("%s: got %v (%v)", what, ok, err)
		}
	}
	check("the frame's document is out of the review screen's reach",
		`document.querySelector("iframe#snapshot").contentDocument === null`)
	check("the header names the captured page",
		`document.querySelector("header h1").textContent.trim().length > 0`)
	check("the header links to the original",
		`document.querySelector("header a").href === "http://fixture.test/"`)

	// The owner is not happy with the preview and captures again. The page
	// goes back to waiting and then shows the new preview by itself.
	click := func(id string) {
		t.Helper()
		if _, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`(() => { document.getElementById("`+id+`").click(); return true; })()`)); err != nil {
			t.Fatalf("click %s: %v", id, err)
		}
	}
	snapshotOnShow := `document.querySelector('input[name="snapshot"]')?.value`
	first, err := chromedp.Run(ctx, chromedp.Evaluate[string](snapshotOnShow))
	if err != nil || first == "" {
		t.Fatalf("no snapshot in the preview: %q %v", first, err)
	}
	click("retry")
	waitFor(t, ctx, "a new preview after capturing again",
		`(() => { const v = `+snapshotOnShow+`; return typeof v === "string" && v !== "`+first+`"; })()`)

	// Accepting makes the review live: the preview bar goes, the page stays.
	click("accept")
	waitFor(t, ctx, "the review to go live",
		`document.getElementById("review")?.dataset.live === "true" &&
		 document.getElementById("accept") === null &&
		 document.querySelector("iframe#snapshot")?.dataset.sized === "true"`)
}

// browserTab is a tab in the test browser, for tests with many steps.
type browserTab struct{ ctx context.Context }

func openBrowserTab(t *testing.T) *browserTab {
	t.Helper()
	alloc, cancelAlloc := remote.NewAllocator(context.Background(), env(t, "BROWSER_URL"))
	t.Cleanup(cancelAlloc)
	tab, cancelTab := chromedp.NewContext(alloc)
	t.Cleanup(cancelTab)
	ctx, cancel := context.WithTimeout(tab, 5*time.Minute)
	t.Cleanup(cancel)
	opened := &browserTab{ctx: ctx}
	owner, _ := team(t)
	opened.signIn(t, owner)
	return opened
}

// signIn makes the browser the given person's: it holds their session. All
// tabs share the browser's cookies, so every test says who it is. A person
// with no session signs the browser out.
func (tab *browserTab) signIn(t *testing.T, who person) {
	t.Helper()
	var err error
	httpOnly := true
	if who.Session == "" {
		_, err = chromedp.Call(tab.ctx, network.DeleteCookies, network.DeleteCookiesParams{
			Name: sessionCookie, URL: appOriginInDocker,
		})
	} else {
		_, err = chromedp.Call(tab.ctx, network.SetCookie, network.SetCookieParams{
			Name: sessionCookie, Value: who.Session, URL: appOriginInDocker, HTTPOnly: &httpOnly,
		})
	}
	if err != nil {
		t.Fatalf("set the browser's session: %v", err)
	}
}

func (tab *browserTab) viewport(t *testing.T, width, height int64) {
	t.Helper()
	if err := chromedp.Do(tab.ctx, chromedp.EmulateViewport(width, height)); err != nil {
		t.Fatalf("set viewport: %v", err)
	}
}

func (tab *browserTab) navigate(t *testing.T, address string) {
	t.Helper()
	if err := chromedp.Do(tab.ctx, chromedp.Navigate(address)); err != nil {
		t.Fatalf("open %s: %v", address, err)
	}
}

// waitFor polls a JavaScript condition in the page until it is true.
func (tab *browserTab) waitFor(t *testing.T, what, condition string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if ok, err := chromedp.Run(tab.ctx, chromedp.Evaluate[bool](condition)); err == nil && ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	html, _ := chromedp.Run(tab.ctx, chromedp.Evaluate[string](`document.querySelector("main")?.outerHTML ?? document.documentElement.outerHTML`))
	t.Fatalf("timed out waiting for %s. Page:\n%s", what, html)
}
