//go:build e2e

// Package e2e holds tests that run against the full Compose stack, started
// with the test fixture site: `task test:e2e` does that and sets BASE_URL
// (the app), SNAPSHOT_URL (the snapshot origin) and BROWSER_URL (a Chrome to
// drive), all as reachable from this machine.
package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// fixtureURL is the test site as the capture browser reaches it, inside
// Docker.
const fixtureURL = "http://fixture.test/"

// The server is configured with these origins for the tests, because the
// test browser reaches it by service name.
const (
	appOriginInDocker      = "http://server:8080"
	snapshotOriginInDocker = "http://server:8081"
)

func env(t *testing.T, key string) string {
	t.Helper()
	value := os.Getenv(key)
	if value == "" {
		t.Fatalf("%s is not set; run these tests with `task test:e2e`", key)
	}
	return strings.TrimRight(value, "/")
}

// client does not follow redirects, so tests can see them.
var client = &http.Client{
	Timeout:       15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type response struct {
	Code   int
	Header http.Header
	Body   string
}

func do(t *testing.T, method, target string, form url.Values) response {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(t.Context(), method, target, body)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close() //nolint:errcheck // test helper
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", target, err)
	}
	return response{Code: resp.StatusCode, Header: resp.Header, Body: string(data)}
}

func get(t *testing.T, target string) response { return do(t, http.MethodGet, target, nil) }

// createReview submits a URL and returns the new review's id.
func createReview(t *testing.T, pageURL string) string {
	t.Helper()
	resp := do(t, http.MethodPost, env(t, "BASE_URL")+"/reviews", url.Values{"url": {pageURL}})
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("create review for %s: status %d, body %q", pageURL, resp.Code, resp.Body)
	}
	location := resp.Header.Get("Location")
	if !strings.HasPrefix(location, "/reviews/") {
		t.Fatalf("redirected to %q, want /reviews/<id>", location)
	}
	return strings.TrimPrefix(location, "/reviews/")
}

// waitForCapture polls until the review's capture has finished and returns
// its final status.
func waitForCapture(t *testing.T, reviewID string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for {
		resp := get(t, env(t, "BASE_URL")+"/api/reviews/"+reviewID+"/snapshot")
		var body struct{ Status string }
		if err := json.Unmarshal([]byte(resp.Body), &body); err != nil {
			t.Fatalf("status response %d %q: %v", resp.Code, resp.Body, err)
		}
		if body.Status == "ready" || body.Status == "failed" {
			return body.Status
		}
		select {
		case <-ctx.Done():
			t.Fatalf("capture still %q after two minutes", body.Status)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

var frameSrc = regexp.MustCompile(`<iframe[^>]*\ssrc="([^"]+)"`)

// snapshotURL returns the address of a ready review's snapshot document, as
// reachable from this machine.
func snapshotURL(t *testing.T, reviewID string) string {
	t.Helper()
	page := get(t, env(t, "BASE_URL")+"/reviews/"+reviewID)
	match := frameSrc.FindStringSubmatch(page.Body)
	if match == nil {
		t.Fatalf("review page has no snapshot frame:\n%s", page.Body)
	}
	if !strings.HasPrefix(match[1], snapshotOriginInDocker+"/") {
		t.Fatalf("frame src %q is not on the snapshot origin", match[1])
	}
	return env(t, "SNAPSHOT_URL") + strings.TrimPrefix(match[1], snapshotOriginInDocker)
}

func TestStackIsHealthy(t *testing.T) {
	resp := get(t, env(t, "BASE_URL")+"/healthz")
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body, `"database":"ok"`) {
		t.Fatalf("healthz = %d %s, want 200 with database ok", resp.Code, resp.Body)
	}
}

func TestCreateReviewAndViewSnapshot(t *testing.T) {
	reviewID := createReview(t, fixtureURL)
	if status := waitForCapture(t, reviewID); status != "ready" {
		page := get(t, env(t, "BASE_URL")+"/reviews/"+reviewID)
		t.Fatalf("capture ended %q, want ready:\n%s", status, page.Body)
	}

	t.Run("review page shows where the snapshot came from", func(t *testing.T) {
		page := get(t, env(t, "BASE_URL")+"/reviews/"+reviewID)
		for _, want := range []string{
			`href="` + fixtureURL + `"`, // link to the original
			"captured <time",            // capture date
			`sandbox="allow-scripts"`,   // scripts only: no same-origin, forms, popups or navigation
		} {
			if !strings.Contains(page.Body, want) {
				t.Errorf("review page lacks %q", want)
			}
		}
		if strings.Contains(page.Body, "allow-same-origin") {
			t.Error("the snapshot frame must not be given allow-same-origin")
		}
		csp := page.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-src "+snapshotOriginInDocker) || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("app CSP = %q", csp)
		}
	})

	docURL := snapshotURL(t, reviewID)
	doc := get(t, docURL)
	if doc.Code != http.StatusOK {
		t.Fatalf("snapshot document: status %d %q", doc.Code, doc.Body)
	}

	t.Run("snapshot is the rendered page without its scripts", func(t *testing.T) {
		for _, want := range []string{"Fixture heading", "Added by a script before capture.", "The end of a long page."} {
			if !strings.Contains(doc.Body, want) {
				t.Errorf("snapshot lacks %q", want)
			}
		}
		for _, banned := range []string{"alert(1)", "javascript:", "onload", "onerror", "<iframe", "app.js", "scriptRan = "} {
			if strings.Contains(doc.Body, banned) {
				t.Errorf("snapshot contains %q", banned)
			}
		}
		agent := `<script src="` + snapshotOriginInDocker + `/agent.js"></script>`
		if strings.Count(doc.Body, "<script") != 1 || !strings.Contains(doc.Body, agent) {
			t.Errorf("snapshot should contain exactly one script, ours:\n%s", doc.Body)
		}
		if !strings.Contains(doc.Body, `href="http://fixture.test/other.html"`) {
			t.Error("links do not lead back to the original site")
		}
	})

	t.Run("snapshot responses carry the isolation policy", func(t *testing.T) {
		csp := doc.Header.Get("Content-Security-Policy")
		for _, want := range []string{
			"default-src 'none'",
			"script-src " + snapshotOriginInDocker + "/agent.js;",
			"frame-ancestors " + appOriginInDocker,
			"form-action 'none'",
			"base-uri 'none'",
		} {
			if !strings.Contains(csp, want) {
				t.Errorf("CSP %q lacks %q", csp, want)
			}
		}
		if strings.Contains(strings.SplitN(csp, "style-src", 2)[0], "unsafe-inline") {
			t.Errorf("script-src must not allow inline scripts: %q", csp)
		}
		if got := doc.Header.Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("Referrer-Policy = %q, want no-referrer", got)
		}
		if got := doc.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
	})

	assetRef := regexp.MustCompile(`a/[0-9a-f]{64}\.(png|css)`)
	refs := assetRef.FindAllString(doc.Body, -1)

	t.Run("assets are served with their content type and the same policy", func(t *testing.T) {
		seen := map[string]bool{}
		for _, ref := range refs {
			asset := get(t, docURL+ref)
			if asset.Code != http.StatusOK {
				t.Errorf("%s: status %d", ref, asset.Code)
				continue
			}
			contentType := asset.Header.Get("Content-Type")
			seen[contentType] = true
			if strings.HasSuffix(ref, ".png") != (contentType == "image/png") {
				t.Errorf("%s served as %q", ref, contentType)
			}
			if !strings.Contains(asset.Header.Get("Content-Security-Policy"), "default-src 'none'") {
				t.Errorf("%s served without the policy", ref)
			}
		}
		if !seen["image/png"] || !seen["text/css"] {
			t.Errorf("expected an image and a stylesheet among %v", refs)
		}
	})

	t.Run("a snapshot cannot be opened without a valid token", func(t *testing.T) {
		parsed, err := url.Parse(docURL)
		if err != nil {
			t.Fatal(err)
		}
		token := strings.Trim(parsed.Path, "/")
		origin := env(t, "SNAPSHOT_URL")

		last := token[len(token)-1]
		replacement := byte('A')
		if last == 'A' {
			replacement = 'B'
		}
		altered := token[:len(token)-1] + string(replacement)

		for name, path := range map[string]string{
			"altered token":   "/" + altered + "/",
			"truncated token": "/" + token[:20] + "/",
			"made-up token":   "/not-a-token/",
			"altered, asset":  "/" + altered + "/" + refs[0],
		} {
			if resp := get(t, origin+path); resp.Code != http.StatusForbidden {
				t.Errorf("%s: status %d, want 403", name, resp.Code)
			}
		}
		if resp := get(t, origin+"/"); resp.Code != http.StatusNotFound {
			t.Errorf("no token: status %d, want 404", resp.Code)
		}
	})

	t.Run("a token only opens its own snapshot's assets", func(t *testing.T) {
		otherID := createReview(t, fixtureURL+"other.html")
		if status := waitForCapture(t, otherID); status != "ready" {
			t.Fatalf("second capture ended %q", status)
		}
		otherDoc := snapshotURL(t, otherID)
		if resp := get(t, otherDoc+refs[0]); resp.Code != http.StatusNotFound {
			t.Errorf("another snapshot's token fetched this asset: status %d, want 404", resp.Code)
		}
	})

	t.Run("the two origins do not serve each other's content", func(t *testing.T) {
		parsed, _ := url.Parse(docURL)
		if resp := get(t, env(t, "BASE_URL")+parsed.Path); resp.Code != http.StatusNotFound {
			t.Errorf("snapshot on the app origin: status %d, want 404", resp.Code)
		}
		for _, path := range []string{"/healthz", "/reviews/" + reviewID, "/static/app.css"} {
			if resp := get(t, env(t, "SNAPSHOT_URL")+path); resp.Code == http.StatusOK {
				t.Errorf("app path %s answered on the snapshot origin", path)
			}
		}
	})
}

func TestAddressesThatAreNotPublicPagesAreTurnedAway(t *testing.T) {
	for _, bad := range []string{
		"",
		"not a url",
		"ftp://example.com/file",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"http://localhost/",
		"http://127.0.0.1/",
		"http://[::1]/",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://postgres/",
		"http://user:pass@example.com/",
		"https://example.com:8443/",
	} {
		resp := do(t, http.MethodPost, env(t, "BASE_URL")+"/reviews", url.Values{"url": {bad}})
		if resp.Code != http.StatusUnprocessableEntity {
			t.Errorf("%q: status %d, want 422", bad, resp.Code)
		}
		if !strings.Contains(resp.Body, `role="alert"`) {
			t.Errorf("%q: the form does not explain what is wrong", bad)
		}
	}
}

// Names that pass the first check but resolve to private addresses are
// stopped by the egress proxy when the browser tries to connect.
func TestInternalServicesAreNotCaptured(t *testing.T) {
	for _, internal := range []string{
		"http://server.links_default/healthz", // another service, plain HTTP
		"https://postgres.links_default/",     // another service, through a tunnel
	} {
		reviewID := createReview(t, internal)
		if status := waitForCapture(t, reviewID); status != "failed" {
			t.Errorf("%s: capture ended %q, want failed", internal, status)
			continue
		}
		page := get(t, env(t, "BASE_URL")+"/reviews/"+reviewID)
		if !strings.Contains(page.Body, "could not be captured") || strings.Contains(page.Body, "<iframe") {
			t.Errorf("%s: failed review page is wrong:\n%s", internal, page.Body)
		}
		if strings.Contains(page.Body, `"database"`) {
			t.Errorf("%s: internal content reached the page", internal)
		}
	}
}

func TestUnknownReviewIsNotFound(t *testing.T) {
	for _, path := range []string{
		"/reviews/01900000-0000-7000-8000-000000000000",
		"/reviews/not-an-id",
		"/api/reviews/01900000-0000-7000-8000-000000000000/snapshot",
	} {
		if resp := get(t, env(t, "BASE_URL")+path); resp.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, resp.Code)
		}
	}
}
