package capture

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
)

// Limits on what one snapshot may hold.
const (
	maxAssetBytes    = 10 << 20
	maxSnapshotBytes = 20 << 20
	maxAssets        = 500
	maxImportDepth   = 5
	fetchConcurrency = 8
)

// Asset is one captured sub-resource, named by the hash of its content.
type Asset struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int    `json:"size"`
	SourceURL   string `json:"source_url"`
	Data        []byte `json:"-"`
}

// Failure records a sub-resource that could not be captured.
type Failure struct {
	URL    string `json:"url"`
	Reason string `json:"reason"`
}

// downloader fetches one URL and returns its body and content type.
type downloader func(ctx context.Context, url string) (data []byte, contentType string, err error)

// ErrTooLarge is returned when a page needs more assets, or more bytes, than
// one snapshot may hold.
var ErrTooLarge = errors.New("the page is too large to capture")

// fetcher downloads assets once each and stores them by content hash.
type fetcher struct {
	download  downloader
	slots     chan struct{}
	maxAssets int
	maxBytes  int

	mu       sync.Mutex
	byURL    map[string]*fetchEntry
	assets   map[string]*Asset
	failures []Failure
	bytes    int
	tooLarge bool
}

type fetchEntry struct {
	done chan struct{}
	name string
}

func newFetcher(download downloader) *fetcher {
	return &fetcher{
		download:  download,
		maxAssets: maxAssets,
		maxBytes:  maxSnapshotBytes,
		slots:     make(chan struct{}, fetchConcurrency),
		byURL:     map[string]*fetchEntry{},
		assets:    map[string]*Asset{},
	}
}

// get captures the resource at rawURL and returns its asset name, or "" if it
// could not be captured. chain lists the stylesheets currently being
// processed, to stop import loops.
func (f *fetcher) get(ctx context.Context, rawURL string, chain []string) string {
	f.mu.Lock()
	if entry, ok := f.byURL[rawURL]; ok {
		f.mu.Unlock()
		if slices.Contains(chain, rawURL) {
			return "" // import loop
		}
		select {
		case <-entry.done:
			return entry.name
		case <-ctx.Done():
			return ""
		}
	}
	entry := &fetchEntry{done: make(chan struct{})}
	f.byURL[rawURL] = entry
	f.mu.Unlock()
	defer close(entry.done)

	asset, err := f.capture(ctx, rawURL, chain)
	if err != nil {
		f.mu.Lock()
		f.failures = append(f.failures, Failure{URL: rawURL, Reason: err.Error()})
		f.mu.Unlock()
		return ""
	}
	entry.name = asset.Name
	return asset.Name
}

func (f *fetcher) capture(ctx context.Context, rawURL string, chain []string) (*Asset, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("not an http(s) URL")
	}

	f.mu.Lock()
	if len(f.assets) >= f.maxAssets || f.bytes >= f.maxBytes {
		f.tooLarge = true
	}
	full := f.tooLarge
	f.mu.Unlock()
	if full {
		return nil, ErrTooLarge
	}

	f.slots <- struct{}{}
	data, contentType, err := f.download(ctx, rawURL)
	<-f.slots
	if err != nil {
		return nil, err
	}
	if len(data) > maxAssetBytes {
		return nil, errors.New("asset too large")
	}
	if parsed, _, err := mime.ParseMediaType(contentType); err == nil {
		contentType = parsed
	} else {
		contentType = http.DetectContentType(data)
	}

	if isCSS(contentType, parsed.Path) {
		contentType = "text/css"
		if len(chain) >= maxImportDepth {
			return nil, errors.New("stylesheet imports nested too deeply")
		}
		inner := append(slices.Clone(chain), rawURL)
		css := rewriteCSS(string(data), func(ref string) string {
			abs, err := parsed.Parse(ref)
			if err != nil {
				return blankURL
			}
			// Assets sit side by side, so a stylesheet refers to others by name.
			if name := f.get(ctx, abs.String(), inner); name != "" {
				return name
			}
			return blankURL
		})
		data = []byte(css)
	}

	sum := sha256.Sum256(data)
	asset := &Asset{
		Name:        hex.EncodeToString(sum[:]) + extension(contentType, parsed.Path),
		ContentType: contentType,
		Size:        len(data),
		SourceURL:   rawURL,
		Data:        data,
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.assets[asset.Name]; !exists {
		if f.bytes+asset.Size > f.maxBytes {
			f.tooLarge = true
			return nil, ErrTooLarge
		}
		f.assets[asset.Name] = asset
		f.bytes += asset.Size
	}
	return asset, nil
}

func isCSS(contentType, urlPath string) bool {
	return contentType == "text/css" || strings.HasSuffix(strings.ToLower(urlPath), ".css")
}

// extensions maps content types to file extensions. The extension is only a
// hint for tools that open a snapshot folder from disk; the server will send
// the stored content type.
var extensions = map[string]string{
	"text/css":                 ".css",
	"image/png":                ".png",
	"image/jpeg":               ".jpg",
	"image/gif":                ".gif",
	"image/webp":               ".webp",
	"image/avif":               ".avif",
	"image/svg+xml":            ".svg",
	"image/x-icon":             ".ico",
	"image/vnd.microsoft.icon": ".ico",
	"font/woff":                ".woff",
	"font/woff2":               ".woff2",
	"font/ttf":                 ".ttf",
	"font/otf":                 ".otf",
	"application/font-woff":    ".woff",
	"application/font-woff2":   ".woff2",
}

func extension(contentType, urlPath string) string {
	if ext, ok := extensions[contentType]; ok {
		return ext
	}
	ext := strings.ToLower(path.Ext(urlPath))
	for _, known := range extensions {
		if ext == known {
			return ext
		}
	}
	return ""
}

// sortedAssets returns the captured assets ordered by name.
func (f *fetcher) sortedAssets() []*Asset {
	f.mu.Lock()
	defer f.mu.Unlock()
	assets := make([]*Asset, 0, len(f.assets))
	for _, a := range f.assets {
		assets = append(assets, a)
	}
	slices.SortFunc(assets, func(a, b *Asset) int { return strings.Compare(a.Name, b.Name) })
	return assets
}
