package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// Snapshot is a frozen copy of a page: a script-free HTML document and the
// assets it refers to.
type Snapshot struct {
	URL        string    `json:"url"`
	FinalURL   string    `json:"final_url"`
	Title      string    `json:"title"`
	CapturedAt time.Time `json:"captured_at"`
	Seconds    float64   `json:"seconds"`
	HTMLBytes  int       `json:"html_bytes"`
	TotalBytes int       `json:"total_bytes"`
	Assets     []*Asset  `json:"assets"`
	Failures   []Failure `json:"failures"`
	Warnings   []string  `json:"warnings"`
	// Blocked is set when the site answered with a bot check or similar
	// interstitial, so the snapshot is not of the page that was asked for.
	Blocked bool `json:"blocked"`

	// Live describes the page as it rendered before it was frozen.
	Live      Metrics `json:"live"`
	LiveShots Shots   `json:"-"`
	HTML      []byte  `json:"-"`
}

// StatusError is returned when the page itself answered with an HTTP error.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("the page answered with status %d", e.Code) }

// Options adjusts a capture.
type Options struct {
	// Screenshots also records what the live page looked like.
	Screenshots bool
}

// Capture loads pageURL in the browser and freezes it.
func (b *Browser) Capture(ctx context.Context, pageURL string, opts Options) (*Snapshot, error) {
	parsed, err := url.Parse(pageURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("%q is not an http(s) URL", pageURL)
	}

	started := time.Now()
	t, err := b.newTab()
	if err != nil {
		return nil, err
	}
	defer t.close()

	snap := &Snapshot{URL: pageURL, CapturedAt: started.UTC()}
	if snap.Warnings, err = t.settle(pageURL); err != nil {
		return nil, err
	}
	if t.status >= 400 {
		return nil, &StatusError{Code: t.status}
	}
	if snap.Live, err = t.metrics(); err != nil {
		return nil, err
	}
	if opts.Screenshots {
		if snap.LiveShots, err = t.shots(); err != nil {
			return nil, err
		}
	}

	page, err := t.serialize()
	if err != nil {
		return nil, err
	}
	snap.FinalURL, snap.Title = page.FinalURL, page.Title
	snap.Blocked = looksBlocked(page.Title)
	if page.ShadowRoots > 0 {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("%d shadow roots were not captured", page.ShadowRoots))
	}

	base, err := url.Parse(page.BaseURI)
	if err != nil {
		return nil, fmt.Errorf("parse base URL %q: %w", page.BaseURI, err)
	}
	doc, err := html.Parse(strings.NewReader(page.HTML))
	if err != nil {
		return nil, fmt.Errorf("parse serialised page: %w", err)
	}

	if err := t.useMainFrame(); err != nil {
		return nil, err
	}
	fetcher := newFetcher(t.download)
	(&rewriter{ctx: ctx, base: base, fetcher: fetcher}).process(doc)
	if fetcher.tooLarge {
		return nil, ErrTooLarge
	}

	var out bytes.Buffer
	if err := html.Render(&out, doc); err != nil {
		return nil, fmt.Errorf("render snapshot: %w", err)
	}
	snap.HTML = out.Bytes()
	snap.HTMLBytes = len(snap.HTML)
	if snap.HTMLBytes+fetcher.bytes > maxSnapshotBytes {
		return nil, ErrTooLarge
	}
	snap.Assets = fetcher.sortedAssets()
	snap.Failures = append([]Failure{}, fetcher.failures...)
	snap.TotalBytes = snap.HTMLBytes + fetcher.bytes
	snap.Seconds = time.Since(started).Seconds()
	return snap, nil
}

// Write stores the snapshot in dir as index.html, an a/ folder of assets and
// a manifest.json describing the capture.
func (s *Snapshot) Write(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, assetDir), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), s.HTML, 0o600); err != nil {
		return err
	}
	for _, asset := range s.Assets {
		if err := os.WriteFile(filepath.Join(dir, assetDir, asset.Name), asset.Data, 0o600); err != nil {
			return err
		}
	}
	if len(s.LiveShots.Top) > 0 {
		if err := s.LiveShots.Write(dir, "live"); err != nil {
			return err
		}
	}
	manifest, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o600)
}

// Write stores the screenshots in dir as <prefix>-top.jpg and
// <prefix>-middle.jpg.
func (s Shots) Write(dir, prefix string) error {
	if err := os.WriteFile(filepath.Join(dir, prefix+"-top.jpg"), s.Top, 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, prefix+"-middle.jpg"), s.Middle, 0o600)
}

// blockTitles are page titles used by common bot checks.
var blockTitles = []string{
	"checking your browser", "just a moment", "attention required", "access denied",
	"are you a robot", "verify you are human", "security check", "pardon our interruption",
}

func looksBlocked(title string) bool {
	title = strings.ToLower(title)
	for _, marker := range blockTitles {
		if strings.Contains(title, marker) {
			return true
		}
	}
	return false
}
