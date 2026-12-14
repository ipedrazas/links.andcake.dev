//go:build integration

package reviews_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ipedrazas/links.andcake.dev/internal/capture"
	"github.com/ipedrazas/links.andcake.dev/internal/jobs"
	"github.com/ipedrazas/links.andcake.dev/internal/objectstore"
	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
	"github.com/ipedrazas/links.andcake.dev/internal/testdb"
)

// fakeBrowser returns a canned capture instead of driving Chrome.
type fakeBrowser struct {
	snapshot  *capture.Snapshot
	err       error
	urls      []string
	onCapture func() // called during a capture, if set
}

func (b *fakeBrowser) Capture(_ context.Context, pageURL string, _ capture.Options) (*capture.Snapshot, error) {
	b.urls = append(b.urls, pageURL)
	if b.onCapture != nil {
		b.onCapture()
	}
	return b.snapshot, b.err
}

// memoryStore keeps objects in a map and counts writes.
type memoryStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	puts    map[string]int
	failOn  string // fail writes whose key has this prefix
}

func newMemoryStore() *memoryStore {
	return &memoryStore{objects: map[string][]byte{}, puts: map[string]int{}}
}

func (m *memoryStore) Put(_ context.Context, key, _ string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failOn != "" && strings.HasPrefix(key, m.failOn) {
		return errors.New("storage is down")
	}
	m.objects[key] = data
	m.puts[key]++
	return nil
}

func (m *memoryStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, objectstore.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

const (
	pngHash = "1111111111111111111111111111111111111111111111111111111111111111"
	cssHash = "2222222222222222222222222222222222222222222222222222222222222222"
)

func frozenPage() *capture.Snapshot {
	html := []byte(`<html><body><img src="a/` + pngHash + `.png"></body></html>`)
	return &capture.Snapshot{
		FinalURL:   "https://example.com/post/",
		Title:      "  A post\n about   things ",
		CapturedAt: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
		HTML:       html,
		TotalBytes: len(html) + 7,
		Assets: []*capture.Asset{
			{Name: pngHash + ".png", ContentType: "image/png", Size: 3, Data: []byte("png")},
			{Name: cssHash + ".css", ContentType: "text/css", Size: 4, Data: []byte("body")},
		},
	}
}

type fixture struct {
	pool     *pgxpool.Pool
	queries  *dbgen.Queries
	service  *reviews.Service
	owner    uuid.UUID
	browser  *fakeBrowser
	store    *memoryStore
	capturer *reviews.Capturer
}

func setup(t *testing.T) *fixture {
	t.Helper()
	pool := testdb.New(t)
	logger := slog.New(slog.DiscardHandler)

	queue, err := jobs.NewQueue(pool, logger)
	if err != nil {
		t.Fatalf("NewQueue: %v", err)
	}
	owner, err := reviews.DevUser(t.Context(), pool)
	if err != nil {
		t.Fatalf("DevUser: %v", err)
	}
	f := &fixture{
		pool:    pool,
		queries: dbgen.New(pool),
		service: reviews.NewService(pool, queue),
		owner:   owner,
		browser: &fakeBrowser{snapshot: frozenPage()},
		store:   newMemoryStore(),
	}
	f.capturer = reviews.NewCapturer(pool, f.browser, f.store, logger)
	return f
}

func (f *fixture) create(t *testing.T) *reviews.Review {
	t.Helper()
	review, err := f.service.Create(t.Context(), f.owner, "https://example.com/post")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return review
}

func (f *fixture) pendingCaptureJobs(t *testing.T) int {
	t.Helper()
	var count int
	err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM river_job WHERE kind = 'capture'`).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestCreate(t *testing.T) {
	f := setup(t)

	t.Run("a review starts with a pending snapshot and a capture job", func(t *testing.T) {
		review := f.create(t)
		if review.Snapshot.Status != "pending" || review.Snapshot.Version != 1 {
			t.Errorf("snapshot = %+v, want pending version 1", review.Snapshot)
		}
		if review.CurrentSnapshotID == nil || *review.CurrentSnapshotID != review.Snapshot.ID {
			t.Error("the review does not point at its snapshot")
		}
		if got := f.pendingCaptureJobs(t); got != 1 {
			t.Errorf("%d capture jobs queued, want 1", got)
		}

		loaded, err := f.service.Get(t.Context(), review.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if loaded.SourceUrl != "https://example.com/post" || loaded.Snapshot.ID != review.Snapshot.ID {
			t.Errorf("loaded review = %+v", loaded)
		}
	})

	t.Run("an address that is not a public page creates nothing", func(t *testing.T) {
		before := f.pendingCaptureJobs(t)
		_, err := f.service.Create(t.Context(), f.owner, "http://127.0.0.1/admin")
		var invalid *reviews.InvalidURLError
		if !errors.As(err, &invalid) {
			t.Fatalf("error = %v, want InvalidURLError", err)
		}
		if got := f.pendingCaptureJobs(t); got != before {
			t.Errorf("a capture job was queued for a refused address")
		}
	})

	t.Run("an unknown review is not found", func(t *testing.T) {
		if _, err := f.service.Get(t.Context(), uuid.New()); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("error = %v, want ErrNotFound", err)
		}
	})
}

func TestCaptureStoresTheSnapshot(t *testing.T) {
	f := setup(t)
	review := f.create(t)

	if err := f.capturer.Run(t.Context(), review.Snapshot.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}

	loaded, err := f.service.Get(t.Context(), review.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := loaded.Snapshot
	if snapshot.Status != "ready" || snapshot.Error != nil {
		t.Fatalf("snapshot = %+v, want ready", snapshot)
	}
	if loaded.Title != "A post about things" {
		t.Errorf("title = %q, want it tidied to one line", loaded.Title)
	}
	if snapshot.CapturedAt == nil || !snapshot.CapturedAt.Equal(f.browser.snapshot.CapturedAt) {
		t.Errorf("captured_at = %v", snapshot.CapturedAt)
	}
	if snapshot.FinalUrl == nil || *snapshot.FinalUrl != "https://example.com/post/" {
		t.Errorf("final_url = %v", snapshot.FinalUrl)
	}
	if snapshot.ContentHash == nil || len(*snapshot.ContentHash) != 64 {
		t.Errorf("content_hash = %v", snapshot.ContentHash)
	}
	if f.browser.urls[0] != "https://example.com/post" {
		t.Errorf("captured %q", f.browser.urls[0])
	}

	document := f.store.objects[reviews.DocumentKey(snapshot.ID)]
	if !bytes.Equal(document, f.browser.snapshot.HTML) {
		t.Errorf("stored document = %q", document)
	}
	if string(f.store.objects[reviews.AssetKey(pngHash)]) != "png" {
		t.Error("the image was not stored")
	}

	asset, err := f.queries.GetSnapshotAsset(t.Context(), dbgen.GetSnapshotAssetParams{SnapshotID: snapshot.ID, Hash: cssHash})
	if err != nil || asset.ContentType != "text/css" || asset.ByteSize != 4 {
		t.Errorf("stylesheet record = %+v, %v", asset, err)
	}

	t.Run("running the same capture again does nothing", func(t *testing.T) {
		if err := f.capturer.Run(t.Context(), snapshot.ID); err != nil {
			t.Fatalf("second Run: %v", err)
		}
		if len(f.browser.urls) != 1 {
			t.Errorf("the page was captured %d times, want once", len(f.browser.urls))
		}
	})

	t.Run("an asset shared with another snapshot is stored once", func(t *testing.T) {
		second := f.create(t)
		if err := f.capturer.Run(t.Context(), second.Snapshot.ID); err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got := f.store.puts[reviews.AssetKey(pngHash)]; got != 1 {
			t.Errorf("the shared image was uploaded %d times, want once", got)
		}
		// But each snapshot can see it, and only its own snapshots can.
		for _, id := range []uuid.UUID{snapshot.ID, second.Snapshot.ID} {
			if _, err := f.queries.GetSnapshotAsset(t.Context(), dbgen.GetSnapshotAssetParams{SnapshotID: id, Hash: pngHash}); err != nil {
				t.Errorf("snapshot %s cannot see the shared image: %v", id, err)
			}
		}
		_, err := f.queries.GetSnapshotAsset(t.Context(), dbgen.GetSnapshotAssetParams{SnapshotID: uuid.New(), Hash: pngHash})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("an unrelated snapshot can see the image: %v", err)
		}
	})
}

func TestCaptureFailuresAreRecordedWithAReason(t *testing.T) {
	blocked := frozenPage()
	blocked.Blocked = true

	tests := []struct {
		name       string
		browser    *fakeBrowser
		storeFails string
		wantReason string
	}{
		{"page too large", &fakeBrowser{err: capture.ErrTooLarge}, "", "too large"},
		{"page too slow", &fakeBrowser{err: context.DeadlineExceeded}, "", "too long"},
		{"site refuses", &fakeBrowser{err: &capture.StatusError{Code: 403}}, "", "refused the request (status 403)"},
		{"page missing", &fakeBrowser{err: &capture.StatusError{Code: 404}}, "", "no page at that address"},
		{"server error", &fakeBrowser{err: &capture.StatusError{Code: 500}}, "", "status 500"},
		{"unreachable", &fakeBrowser{err: errors.New("navigate: page load error net::ERR_NAME_NOT_RESOLVED")}, "", "could not be reached"},
		{"bot check", &fakeBrowser{snapshot: blocked}, "", "bot check"},
		{"unexpected error", &fakeBrowser{err: errors.New("pq: secret internal detail")}, "", "Something went wrong"},
		{"asset storage down", &fakeBrowser{snapshot: frozenPage()}, "assets/", "Something went wrong"},
		{"document storage down", &fakeBrowser{snapshot: frozenPage()}, "snapshots/", "Something went wrong"},
	}

	f := setup(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newMemoryStore()
			store.failOn = tt.storeFails
			capturer := reviews.NewCapturer(f.pool, tt.browser, store, slog.New(slog.DiscardHandler))
			review := f.create(t)

			if err := capturer.Run(t.Context(), review.Snapshot.ID); err == nil {
				t.Error("Run returned no error for the logs")
			}

			loaded, err := f.service.Get(t.Context(), review.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Snapshot.Status != "failed" || loaded.Snapshot.Error == nil {
				t.Fatalf("snapshot = %+v, want failed with a reason", loaded.Snapshot)
			}
			reason := *loaded.Snapshot.Error
			if !strings.Contains(reason, tt.wantReason) {
				t.Errorf("reason = %q, want it to mention %q", reason, tt.wantReason)
			}
			if strings.Contains(reason, "secret") || strings.Contains(reason, "storage is down") {
				t.Errorf("reason leaks internal detail: %q", reason)
			}
		})
	}
}

// A worker that is shut down mid-capture has its context cancelled. The
// snapshot must still end up failed, not stuck in "capturing" for ever.
func TestCaptureRecordsFailureEvenWhenCancelled(t *testing.T) {
	f := setup(t)
	review := f.create(t)

	ctx, cancel := context.WithCancel(t.Context())
	f.browser.snapshot = nil
	f.browser.err = context.Canceled
	f.browser.onCapture = cancel // the context dies while the page is loading

	if err := f.capturer.Run(ctx, review.Snapshot.ID); err == nil {
		t.Error("Run returned no error")
	}
	if ctx.Err() == nil {
		t.Fatal("test setup: the context was not cancelled")
	}

	loaded, err := f.service.Get(t.Context(), review.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Snapshot.Status != "failed" {
		t.Errorf("status = %q, want failed", loaded.Snapshot.Status)
	}
}
