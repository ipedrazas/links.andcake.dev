//go:build e2e

// Package e2e holds tests that run against the full Compose stack. Set
// BASE_URL to the server under test; `task test:e2e` does this for you.
package e2e

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func baseURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("BASE_URL")
	if url == "" {
		t.Fatal("BASE_URL is not set; run these tests with `task test:e2e`")
	}
	return strings.TrimRight(url, "/")
}

func fetch(t *testing.T, url string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build request for %s: %v", url, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close() //nolint:errcheck // test helper
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, string(body)
}

func TestStackIsHealthy(t *testing.T) {
	code, body := fetch(t, baseURL(t)+"/healthz")
	if code != http.StatusOK || !strings.Contains(body, `"database":"ok"`) {
		t.Fatalf("healthz = %d %s, want 200 with database ok", code, body)
	}
}

func TestIndexPageAndBundleAreServed(t *testing.T) {
	base := baseURL(t)

	code, body := fetch(t, base+"/")
	if code != http.StatusOK {
		t.Fatalf("index status = %d, want 200", code)
	}
	const bundle = "/static/dist/review.js"
	if !strings.Contains(body, bundle) {
		t.Fatalf("index page does not reference %s", bundle)
	}

	if code, js := fetch(t, base+bundle); code != http.StatusOK || js == "" {
		t.Fatalf("bundle status = %d, length %d; want 200 and non-empty", code, len(js))
	}
}
