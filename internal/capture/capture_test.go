package capture

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// onePixelPNG is a valid 1x1 transparent PNG.
var onePixelPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89" +
	"\x00\x00\x00\rIDATx\x9cc\xf8\xff\xff?\x00\x05\xfe\x02\xfe\xa75\x81\x84\x00\x00\x00\x00IEND\xaeB`\x82")

func assetServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	serve := func(path, contentType, body string) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = w.Write([]byte(body))
		})
	}
	serve("/pixel.png", "image/png", string(onePixelPNG))
	serve("/css/main.css", "text/css", `@import "more.css"; body { background: url(../pixel.png) } .gone { background: url(/missing.png) }`)
	serve("/css/more.css", "text/css", `@import "main.css"; h1 { color: red }`) // import loop
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// httpDownload stands in for the browser: it fetches with Go's HTTP client.
func httpDownload(ctx context.Context, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close() //nolint:errcheck // test helper
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(resp.Body)
	return data, resp.Header.Get("Content-Type"), err
}

// freeze runs the HTML through the same cleaning a capture applies.
func freeze(t *testing.T, base, page string) (string, *fetcher) {
	t.Helper()
	baseURL, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	f := newFetcher(httpDownload)
	(&rewriter{ctx: t.Context(), base: baseURL, fetcher: f}).process(doc)

	var out bytes.Buffer
	if err := html.Render(&out, doc); err != nil {
		t.Fatal(err)
	}
	return out.String(), f
}

func TestFreezeRemovesEverythingThatRunsCode(t *testing.T) {
	out, _ := freeze(t, "https://example.com/post", `<!DOCTYPE html><html><head>
		<base href="https://evil.example/">
		<meta http-equiv="refresh" content="0;url=https://evil.example/">
		<meta http-equiv="Content-Security-Policy" content="default-src *">
		<link rel="preload" href="/app.js" as="script">
		<link rel="modulepreload" href="/mod.js">
		<script src="/app.js"></script>
		</head><body onload="steal()">
		<p onclick="steal()" ONMOUSEOVER="steal()">Text stays</p>
		<a id="a" href="javascript:steal()">one</a>
		<a id="b" href=" JaVa&#9;Script:steal()">two</a>
		<iframe src="https://evil.example/"></iframe>
		<object data="x.swf"></object><embed src="x.swf">
		<form action="https://evil.example/collect"><button formaction="https://evil.example/">go</button></form>
		<svg><script>steal()</script><a xlink:href="javascript:steal()"><text>svg</text></a></svg>
		<noscript><img src="/tracker.gif"></noscript>
		<script>steal()</script>
		</body></html>`)

	lower := strings.ToLower(out)
	for _, banned := range []string{
		"<script", "steal()", "onclick", "onmouseover", "onload", "javascript:", "<iframe", "<object", "<embed",
		"<base", "http-equiv", "evil.example", "preload", "<noscript", "tracker.gif", "formaction",
	} {
		if strings.Contains(lower, banned) {
			t.Errorf("output still contains %q", banned)
		}
	}
	for _, kept := range []string{"Text stays", `<meta charset="utf-8"/>`, "<!DOCTYPE html>", "<form>"} {
		if !strings.Contains(out, kept) {
			t.Errorf("output lost %q", kept)
		}
	}
}

func TestFreezeCapturesAssetsAndRewritesReferences(t *testing.T) {
	server := assetServer(t)
	out, f := freeze(t, server.URL+"/blog/post", `<html><head>
		<link rel="stylesheet" href="/css/main.css">
		<link rel="stylesheet" href="/css/absent.css">
		<style>.hero { background: url("../pixel.png") }</style>
		</head><body>
		<img id="ok" src="../pixel.png">
		<img id="dup" src="/pixel.png">
		<img id="inline" src="data:image/gif;base64,R0lGODlhAQABAAAAACw=">
		<img id="broken" src="/missing.png">
		<p style="background: url(/pixel.png)">styled</p>
		<a href="../about#team">relative link</a>
		<svg><use href="/pixel.png#icon"></use><use href="#local"></use></svg>
		</body></html>`)

	assets := f.sortedAssets()
	names := map[string]string{} // content type -> name
	for _, a := range assets {
		names[a.ContentType] = a.Name
	}
	// pixel.png once (three references), main.css, more.css.
	if len(assets) != 3 {
		t.Fatalf("captured %d assets, want 3: %+v", len(assets), assets)
	}
	png := names["image/png"]
	if !strings.HasSuffix(png, ".png") || len(png) != 64+len(".png") {
		t.Errorf("png asset name = %q, want a sha256 hash plus .png", png)
	}

	if got := strings.Count(out, "a/"+png); got != 5 {
		t.Errorf("document refers to the image %d times, want 5 (two imgs, style element, style attribute, svg use)", got)
	}
	if !strings.Contains(out, `<use href="a/`+png+`#icon">`) || !strings.Contains(out, `<use href="#local">`) {
		t.Error("svg use references were not rewritten with their fragments kept")
	}
	if strings.Contains(out, server.URL+"/pixel.png") || strings.Contains(out, "absent.css") {
		t.Error("document still refers to original asset URLs")
	}
	if !strings.Contains(out, `href="`+server.URL+`/about#team"`) {
		t.Error("relative link was not made absolute")
	}
	if !strings.Contains(out, `data-capture-missing="/missing.png"`) {
		t.Error("an image that could not be fetched is not marked as missing")
	}
	if !strings.Contains(out, `src="data:image/gif;base64,R0lGODlhAQABAAAAACw="`) {
		t.Error("data URL was changed")
	}

	// The stylesheet refers to its sibling assets by bare name, and to
	// anything it could not fetch by an empty data URL.
	var mainCSS string
	for _, a := range assets {
		if strings.Contains(string(a.Data), "body {") {
			mainCSS = string(a.Data)
		}
	}
	if !strings.Contains(mainCSS, `url("`+png+`")`) {
		t.Errorf("stylesheet does not point at the captured image: %s", mainCSS)
	}
	if !strings.Contains(mainCSS, `.gone { background: url("data:,") }`) {
		t.Errorf("missing image in stylesheet was not blanked: %s", mainCSS)
	}
	if strings.Contains(mainCSS, "more.css") {
		t.Errorf("stylesheet still imports by original name: %s", mainCSS)
	}

	failed := map[string]bool{}
	for _, failure := range f.failures {
		failed[strings.TrimPrefix(failure.URL, server.URL)] = true
	}
	if !failed["/missing.png"] || !failed["/css/absent.css"] {
		t.Errorf("failures = %+v, want /missing.png and /css/absent.css recorded", f.failures)
	}
}

func TestRewriteCSS(t *testing.T) {
	resolve := func(ref string) string { return "X(" + ref + ")" }
	tests := []struct{ name, in, want string }{
		{"unquoted", `a{background:url(img.png)}`, `a{background:url("X(img.png)")}`},
		{"double quoted", `a{background:url( "img.png" )}`, `a{background:url("X(img.png)")}`},
		{"single quoted", `a{background:URL('img.png')}`, `a{background:url("X(img.png)")}`},
		{"import string", `@import 'a.css';`, `@import "X(a.css)";`},
		{"import url", `@import url(a.css) screen;`, `@import url("X(a.css)") screen;`},
		{"data url kept", `a{background:url(data:image/png;base64,AAAA)}`, `a{background:url(data:image/png;base64,AAAA)}`},
		{"fragment kept", `a{filter:url(#blur)}`, `a{filter:url(#blur)}`},
		{"several", `@font-face{src:url(a.woff2) format("woff2"),url(a.woff)}`, `@font-face{src:url("X(a.woff2)") format("woff2"),url("X(a.woff)")}`},
		{"no urls", `a{color:red}`, `a{color:red}`},
		{"font-display optional", `@font-face{font-display: optional;src:url(a.woff2)}`, `@font-face{font-display: swap;src:url("X(a.woff2)")}`},
		{"font-display fallback", `@font-face{FONT-DISPLAY:fallback}`, `@font-face{FONT-DISPLAY:swap}`},
		{"font-display block kept", `@font-face{font-display:block}`, `@font-face{font-display:block}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rewriteCSS(tt.in, resolve); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestIsScriptURL(t *testing.T) {
	for value, want := range map[string]bool{
		"javascript:alert(1)":      true,
		"  JAVASCRIPT:alert(1)":    true,
		"java\tscript:alert(1)":    true,
		"java\nscript:alert(1)":    true,
		"vbscript:msgbox":          true,
		"https://example.com/":     false,
		"/javascript:not-a-scheme": false,
		"":                         false,
	} {
		if got := isScriptURL(value); got != want {
			t.Errorf("isScriptURL(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestTextCoverage(t *testing.T) {
	tests := []struct {
		name      string
		want, got string
		coverage  float64
	}{
		{"identical", "a b c d", "a b c d", 1},
		{"half missing", "a b c d", "a b", 0.5},
		{"extra words do not count against", "a b", "x a y b z", 1},
		{"repeats are counted", "a a a a", "a", 0.25},
		{"nothing expected", "", "anything", 1},
		{"nothing captured", "a b", "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TextCoverage(tt.want, tt.got); got != tt.coverage {
				t.Errorf("coverage = %v, want %v", got, tt.coverage)
			}
		})
	}
}

func TestLooksBlocked(t *testing.T) {
	for title, want := range map[string]bool{
		"Checking your browser...":      true,
		"Just a moment...":              true,
		"Attention Required! | Example": true,
		"Things You Should Never Do":    false,
		"":                              false,
	} {
		if got := looksBlocked(title); got != want {
			t.Errorf("looksBlocked(%q) = %v, want %v", title, got, want)
		}
	}
}

func TestFetcherStopsAtItsLimits(t *testing.T) {
	// Every URL is a distinct 100-byte asset.
	download := func(_ context.Context, rawURL string) ([]byte, string, error) {
		return []byte(fmt.Sprintf("%-100s", rawURL)), "image/png", nil
	}

	t.Run("number of assets", func(t *testing.T) {
		f := newFetcher(download)
		f.maxAssets = 3
		for i := range 5 {
			f.get(t.Context(), fmt.Sprintf("https://example.com/%d.png", i), nil)
		}
		if !f.tooLarge || len(f.assets) != 3 {
			t.Errorf("tooLarge = %v with %d assets, want true with 3", f.tooLarge, len(f.assets))
		}
	})

	t.Run("total size", func(t *testing.T) {
		f := newFetcher(download)
		f.maxBytes = 250
		for i := range 5 {
			f.get(t.Context(), fmt.Sprintf("https://example.com/%d.png", i), nil)
		}
		if !f.tooLarge || f.bytes > 250 {
			t.Errorf("tooLarge = %v with %d bytes, want true with at most 250", f.tooLarge, f.bytes)
		}
	})

	t.Run("within limits", func(t *testing.T) {
		f := newFetcher(download)
		f.get(t.Context(), "https://example.com/a.png", nil)
		if f.tooLarge {
			t.Error("tooLarge set for one small asset")
		}
	})
}
