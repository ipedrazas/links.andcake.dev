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
	other    uuid.UUID // a reviewer on every review made with create
	stranger uuid.UUID // a member of nothing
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
	f := &fixture{
		pool:    pool,
		queries: dbgen.New(pool),
		service: reviews.NewService(pool, queue),
		browser: &fakeBrowser{snapshot: frozenPage()},
		store:   newMemoryStore(),
	}
	for name, id := range map[string]*uuid.UUID{"Developer": &f.owner, "Reviewer": &f.other, "Stranger": &f.stranger} {
		user, err := f.queries.CreateUser(t.Context(), dbgen.CreateUserParams{
			Email: strings.ToLower(name) + "@example.com", DisplayName: &name,
		})
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		*id = user.ID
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
	err = f.queries.AddMember(t.Context(), dbgen.AddMemberParams{ReviewID: review.ID, UserID: f.other, Role: "reviewer"})
	if err != nil {
		t.Fatalf("AddMember: %v", err)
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

		loaded, err := f.service.Get(t.Context(), review.ID, f.owner)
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
		if _, err := f.service.Get(t.Context(), uuid.New(), f.owner); !errors.Is(err, reviews.ErrNotFound) {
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

	loaded, err := f.service.Get(t.Context(), review.ID, f.owner)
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

			loaded, err := f.service.Get(t.Context(), review.ID, f.owner)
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

	loaded, err := f.service.Get(t.Context(), review.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Snapshot.Status != "failed" {
		t.Errorf("status = %q, want failed", loaded.Snapshot.Status)
	}
}

func (f *fixture) get(t *testing.T, id uuid.UUID) *reviews.Review {
	t.Helper()
	review, err := f.service.Get(t.Context(), id, f.owner)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	return review
}

func (f *fixture) capture(t *testing.T, review *reviews.Review) {
	t.Helper()
	if err := f.capturer.Run(t.Context(), f.get(t, review.ID).Snapshot.ID); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestAccept(t *testing.T) {
	f := setup(t)

	t.Run("a captured snapshot is a preview until accepted", func(t *testing.T) {
		review := f.create(t)
		f.capture(t, review)
		preview := f.get(t, review.ID)
		if preview.Live() || !preview.CanRetry() {
			t.Fatalf("before accepting: live=%v canRetry=%v, want false, true", preview.Live(), preview.CanRetry())
		}

		if err := f.service.Accept(t.Context(), review.ID, preview.Snapshot.ID, f.owner); err != nil {
			t.Fatalf("Accept: %v", err)
		}
		live := f.get(t, review.ID)
		if !live.Live() || live.CanRetry() {
			t.Errorf("after accepting: live=%v canRetry=%v, want true, false", live.Live(), live.CanRetry())
		}

		// Accepting again changes nothing.
		if err := f.service.Accept(t.Context(), review.ID, preview.Snapshot.ID, f.owner); err != nil {
			t.Errorf("second Accept: %v", err)
		}
		if again := f.get(t, review.ID); !again.Snapshot.AcceptedAt.Equal(*live.Snapshot.AcceptedAt) {
			t.Error("accepting twice moved the acceptance time")
		}

		// And an accepted review cannot be thrown away by a retry.
		if err := f.service.Retry(t.Context(), review.ID, f.owner); !errors.Is(err, reviews.ErrConflict) {
			t.Errorf("Retry after accept: %v, want ErrConflict", err)
		}
	})

	t.Run("only a finished capture can be accepted", func(t *testing.T) {
		review := f.create(t)
		if err := f.service.Accept(t.Context(), review.ID, review.Snapshot.ID, f.owner); !errors.Is(err, reviews.ErrConflict) {
			t.Errorf("accepting a pending snapshot: %v, want ErrConflict", err)
		}

		failing := reviews.NewCapturer(f.pool, &fakeBrowser{err: capture.ErrTooLarge}, f.store, slog.New(slog.DiscardHandler))
		_ = failing.Run(t.Context(), review.Snapshot.ID)
		if err := f.service.Accept(t.Context(), review.ID, review.Snapshot.ID, f.owner); !errors.Is(err, reviews.ErrConflict) {
			t.Errorf("accepting a failed snapshot: %v, want ErrConflict", err)
		}
		if f.get(t, review.ID).Live() {
			t.Error("the review went live")
		}
	})

	t.Run("a snapshot that has been replaced cannot be accepted", func(t *testing.T) {
		review := f.create(t)
		f.capture(t, review)
		if err := f.service.Retry(t.Context(), review.ID, f.owner); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		f.capture(t, review)

		if err := f.service.Accept(t.Context(), review.ID, review.Snapshot.ID, f.owner); !errors.Is(err, reviews.ErrConflict) {
			t.Errorf("accepting the old snapshot: %v, want ErrConflict", err)
		}
		other := f.create(t)
		f.capture(t, other)
		if err := f.service.Accept(t.Context(), review.ID, other.Snapshot.ID, f.owner); !errors.Is(err, reviews.ErrConflict) {
			t.Errorf("accepting another review's snapshot: %v, want ErrConflict", err)
		}
		if f.get(t, review.ID).Live() || f.get(t, other.ID).Live() {
			t.Error("a review went live")
		}
	})

	t.Run("unknown review", func(t *testing.T) {
		if err := f.service.Accept(t.Context(), uuid.New(), uuid.New(), f.owner); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("Accept: %v, want ErrNotFound", err)
		}
		if err := f.service.Retry(t.Context(), uuid.New(), f.owner); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("Retry: %v, want ErrNotFound", err)
		}
	})
}

func TestRetry(t *testing.T) {
	f := setup(t)

	t.Run("a new snapshot replaces the old one, which is kept", func(t *testing.T) {
		review := f.create(t)
		f.capture(t, review)
		jobs := f.pendingCaptureJobs(t)

		if err := f.service.Retry(t.Context(), review.ID, f.owner); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		retried := f.get(t, review.ID)
		if retried.Snapshot.ID == review.Snapshot.ID || retried.Snapshot.Version != 2 || retried.Snapshot.Status != "pending" {
			t.Errorf("current snapshot = %+v, want a new pending version 2", retried.Snapshot)
		}
		if got := f.pendingCaptureJobs(t); got != jobs+1 {
			t.Errorf("capture jobs went from %d to %d, want one more", jobs, got)
		}
		old, err := f.queries.GetSnapshot(t.Context(), review.Snapshot.ID)
		if err != nil || old.Status != "ready" || old.AcceptedAt != nil {
			t.Errorf("old snapshot = %+v, %v; want kept, ready, not accepted", old, err)
		}

		// While the new capture runs, a second retry is turned away.
		if err := f.service.Retry(t.Context(), review.ID, f.owner); !errors.Is(err, reviews.ErrConflict) {
			t.Errorf("Retry during a capture: %v, want ErrConflict", err)
		}
	})

	t.Run("a failed capture can be retried", func(t *testing.T) {
		review := f.create(t)
		failing := reviews.NewCapturer(f.pool, &fakeBrowser{err: capture.ErrTooLarge}, f.store, slog.New(slog.DiscardHandler))
		_ = failing.Run(t.Context(), review.Snapshot.ID)
		if failed := f.get(t, review.ID); failed.Snapshot.Status != "failed" || !failed.CanRetry() {
			t.Fatalf("failed review: status %q canRetry %v", failed.Snapshot.Status, failed.CanRetry())
		}

		if err := f.service.Retry(t.Context(), review.ID, f.owner); err != nil {
			t.Fatalf("Retry: %v", err)
		}
		f.capture(t, review)
		if got := f.get(t, review.ID); got.Snapshot.Status != "ready" || got.Snapshot.Error != nil {
			t.Errorf("after retry: %+v", got.Snapshot)
		}
	})

	t.Run("simultaneous retries start one capture", func(t *testing.T) {
		review := f.create(t)
		f.capture(t, review)

		var wg sync.WaitGroup
		results := make([]error, 8)
		for i := range results {
			wg.Go(func() { results[i] = f.service.Retry(context.Background(), review.ID, f.owner) })
		}
		wg.Wait()

		succeeded := 0
		for _, err := range results {
			switch {
			case err == nil:
				succeeded++
			case !errors.Is(err, reviews.ErrConflict):
				t.Errorf("Retry: %v", err)
			}
		}
		if succeeded != 1 || f.get(t, review.ID).Snapshot.Version != 2 {
			t.Errorf("%d retries succeeded and the review is at version %d, want 1 and 2", succeeded, f.get(t, review.ID).Snapshot.Version)
		}
	})
}

// The first success metric of the PRD is the share of captures accepted
// without a retry. A fresh database per test makes the counts exact.
func TestAcceptanceStats(t *testing.T) {
	f := setup(t)
	failing := reviews.NewCapturer(f.pool, &fakeBrowser{err: capture.ErrTooLarge}, f.store, slog.New(slog.DiscardHandler))
	accept := func(review *reviews.Review) {
		t.Helper()
		if err := f.service.Accept(t.Context(), review.ID, f.get(t, review.ID).Snapshot.ID, f.owner); err != nil {
			t.Fatalf("Accept: %v", err)
		}
	}
	retry := func(review *reviews.Review) {
		t.Helper()
		if err := f.service.Retry(t.Context(), review.ID, f.owner); err != nil {
			t.Fatalf("Retry: %v", err)
		}
	}

	// 1. Accepted first time.
	first := f.create(t)
	f.capture(t, first)
	accept(first)

	// 2. Accepted after a retry.
	second := f.create(t)
	f.capture(t, second)
	retry(second)
	f.capture(t, second)
	accept(second)

	// 3. Failed, then retried and accepted.
	third := f.create(t)
	_ = failing.Run(t.Context(), third.Snapshot.ID)
	retry(third)
	f.capture(t, third)
	accept(third)

	// 4. Captured but never accepted.
	fourth := f.create(t)
	f.capture(t, fourth)

	// 5. Still waiting for its capture: not counted at all.
	f.create(t)

	stats, err := f.queries.AcceptanceStats(t.Context())
	if err != nil {
		t.Fatalf("AcceptanceStats: %v", err)
	}
	want := dbgen.AcceptanceStatsRow{ReviewsCaptured: 4, ReviewsAccepted: 3, AcceptedWithoutRetry: 1}
	if stats != want {
		t.Errorf("stats = %+v, want %+v", stats, want)
	}
}

func passage(exact string, start int) reviews.Target {
	return reviews.Target{
		Quote:    reviews.TextQuote{Exact: exact, Prefix: "before ", Suffix: " after"},
		Position: reviews.TextPosition{Start: start, End: start + len(exact)},
	}
}

// liveReview returns a review whose snapshot has been captured and accepted.
func (f *fixture) liveReview(t *testing.T) *reviews.Review {
	t.Helper()
	review := f.create(t)
	f.capture(t, review)
	if err := f.service.Accept(t.Context(), review.ID, review.Snapshot.ID, f.owner); err != nil {
		t.Fatalf("Accept: %v", err)
	}
	return f.get(t, review.ID)
}

func TestThreads(t *testing.T) {
	f := setup(t)
	review := f.liveReview(t)
	comment := func(t *testing.T, target reviews.Target, body string) *reviews.Thread {
		t.Helper()
		thread, err := f.service.CreateThread(t.Context(), review.ID, f.owner, reviews.NewThread{
			SnapshotID: review.Snapshot.ID, Target: target, Body: body,
		})
		if err != nil {
			t.Fatalf("CreateThread: %v", err)
		}
		return thread
	}

	first := comment(t, passage("a passage", 10), "  First comment.\n")
	second := comment(t, passage("another", 300), "Second comment.")

	t.Run("a thread comes back as it was made", func(t *testing.T) {
		if first.Status != "open" || first.Target != passage("a passage", 10) || len(first.Comments) != 1 {
			t.Fatalf("created thread = %+v", first)
		}
		if got := first.Comments[0]; got.Body != "First comment." || got.Author.ID != f.owner || got.Author.Name != "Developer" {
			t.Errorf("first comment = %+v", got)
		}

		listed, err := f.service.ListThreads(t.Context(), review.ID, f.owner)
		if err != nil {
			t.Fatalf("ListThreads: %v", err)
		}
		if listed.SnapshotID != review.Snapshot.ID || len(listed.Threads) != 2 {
			t.Fatalf("listed = %+v", listed)
		}
		for i, want := range []*reviews.Thread{first, second} {
			got := listed.Threads[i]
			if got.ID != want.ID || got.Target != want.Target || len(got.Comments) != 1 ||
				got.Comments[0].ID != want.Comments[0].ID || got.Comments[0].Body != want.Comments[0].Body ||
				*got.Comments[0].Author != *want.Comments[0].Author {
				t.Errorf("thread %d = %+v, want %+v", i, got, want)
			}
		}
	})

	t.Run("each change is recorded as a numbered event", func(t *testing.T) {
		events, err := f.queries.ListEvents(t.Context(), dbgen.ListEventsParams{ReviewID: review.ID, Seq: 0})
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 2 {
			t.Fatalf("%d events, want 2", len(events))
		}
		for i, want := range []*reviews.Thread{first, second} {
			event := events[i]
			if event.Seq != int64(i+1) || event.Type != "thread.created" {
				t.Errorf("event %d = seq %d type %q", i, event.Seq, event.Type)
			}
			if payload := string(event.Payload); !strings.Contains(payload, want.ID.String()) || !strings.Contains(payload, want.Comments[0].ID.String()) {
				t.Errorf("event %d payload = %s", i, payload)
			}
		}
	})

	t.Run("what cannot be saved", func(t *testing.T) {
		long := strings.Repeat("é", reviews.MaxCommentLength)
		comment(t, passage("at the limit", 500), long) // the limit counts characters, not bytes

		before, err := f.service.ListThreads(t.Context(), review.ID, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		for name, input := range map[string]reviews.NewThread{
			"empty comment":    {SnapshotID: review.Snapshot.ID, Target: passage("text", 1), Body: " \n\t "},
			"comment too long": {SnapshotID: review.Snapshot.ID, Target: passage("text", 1), Body: long + "é"},
			"blank selection":  {SnapshotID: review.Snapshot.ID, Target: passage("   ", 1), Body: "Hello"},
			"no selection":     {SnapshotID: review.Snapshot.ID, Body: "Hello"},
		} {
			_, err := f.service.CreateThread(t.Context(), review.ID, f.owner, input)
			var invalid *reviews.InvalidInputError
			if !errors.As(err, &invalid) || invalid.Reason == "" {
				t.Errorf("%s: error = %v, want InvalidInputError", name, err)
			}
		}

		other := f.liveReview(t)
		for name, input := range map[string]struct {
			review   uuid.UUID
			snapshot uuid.UUID
			want     error
		}{
			"another review's snapshot": {review.ID, other.Snapshot.ID, reviews.ErrConflict},
			"unknown snapshot":          {review.ID, uuid.New(), reviews.ErrConflict},
			"unknown review":            {uuid.New(), review.Snapshot.ID, reviews.ErrNotFound},
		} {
			_, err := f.service.CreateThread(t.Context(), input.review, f.owner, reviews.NewThread{
				SnapshotID: input.snapshot, Target: passage("text", 1), Body: "Hello",
			})
			if !errors.Is(err, input.want) {
				t.Errorf("%s: error = %v, want %v", name, err, input.want)
			}
		}

		after, err := f.service.ListThreads(t.Context(), review.ID, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		events, err := f.queries.ListEvents(t.Context(), dbgen.ListEventsParams{ReviewID: review.ID, Seq: 0})
		if err != nil {
			t.Fatal(err)
		}
		if len(after.Threads) != len(before.Threads) || len(events) != len(before.Threads) {
			t.Errorf("refused requests left something behind: %d threads, %d events, want %d of each",
				len(after.Threads), len(events), len(before.Threads))
		}
	})

	t.Run("threads made at the same moment get distinct event numbers", func(t *testing.T) {
		busy := f.liveReview(t)
		var wg sync.WaitGroup
		failures := make([]error, 10)
		for i := range failures {
			wg.Go(func() {
				_, failures[i] = f.service.CreateThread(context.Background(), busy.ID, f.owner, reviews.NewThread{
					SnapshotID: busy.Snapshot.ID, Target: passage("text", 1+i), Body: "Hello",
				})
			})
		}
		wg.Wait()
		for _, err := range failures {
			if err != nil {
				t.Fatalf("CreateThread: %v", err)
			}
		}
		events, err := f.queries.ListEvents(t.Context(), dbgen.ListEventsParams{ReviewID: busy.ID, Seq: 0})
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != len(failures) {
			t.Fatalf("%d events, want %d", len(events), len(failures))
		}
		for i, event := range events {
			if event.Seq != int64(i+1) {
				t.Errorf("event %d has number %d; numbers should run 1, 2, 3… with no gaps", i, event.Seq)
			}
		}
	})
}

// A review is open for comments only once its owner has accepted a
// snapshot (the criterion carried over from phase 4).
func TestNoCommentsBeforeAccepting(t *testing.T) {
	f := setup(t)
	attempt := func(review *reviews.Review) error {
		_, err := f.service.CreateThread(t.Context(), review.ID, f.owner, reviews.NewThread{
			SnapshotID: f.get(t, review.ID).Snapshot.ID, Target: passage("text", 1), Body: "Too early.",
		})
		return err
	}

	review := f.create(t)
	if err := attempt(review); !errors.Is(err, reviews.ErrConflict) {
		t.Errorf("while capturing: error = %v, want ErrConflict", err)
	}
	f.capture(t, review)
	if err := attempt(review); !errors.Is(err, reviews.ErrConflict) {
		t.Errorf("on a preview: error = %v, want ErrConflict", err)
	}
	if err := f.service.Accept(t.Context(), review.ID, review.Snapshot.ID, f.owner); err != nil {
		t.Fatal(err)
	}
	if err := attempt(review); err != nil {
		t.Errorf("once accepted: %v", err)
	}
}

// A review exists only for its members, and some things only for its owner.
func TestAccess(t *testing.T) {
	f := setup(t)
	review := f.liveReview(t)
	thread := f.thread(t, review, "A comment.")
	ctx := t.Context()

	t.Run("to someone who is not a member the review does not exist", func(t *testing.T) {
		target := passage("Selected words", 4)
		for name, err := range map[string]error{
			"get":     second(f.service.Get(ctx, review.ID, f.stranger)),
			"list":    second(f.service.ListThreads(ctx, review.ID, f.stranger)),
			"accept":  f.service.Accept(ctx, review.ID, review.Snapshot.ID, f.stranger),
			"retry":   f.service.Retry(ctx, review.ID, f.stranger),
			"comment": second(f.service.CreateThread(ctx, review.ID, f.stranger, reviews.NewThread{SnapshotID: review.Snapshot.ID, Target: target, Body: "Hi"})),
			"reply":   second(f.service.Reply(ctx, thread.ID, f.stranger, "Hi")),
			"edit":    second(f.service.EditComment(ctx, thread.Comments[0].ID, f.stranger, "Hi")),
			"delete":  second(f.service.DeleteComment(ctx, thread.Comments[0].ID, f.stranger)),
			"resolve": second(f.service.Resolve(ctx, thread.ID, f.stranger)),
			"reopen":  second(f.service.Reopen(ctx, thread.ID, f.stranger)),
		} {
			if !errors.Is(err, reviews.ErrNotFound) {
				t.Errorf("%s: error %v, want ErrNotFound", name, err)
			}
		}
		if got := f.listed(t, review); len(got) != 1 || bodies(got[0]) != "A comment." {
			t.Errorf("the stranger changed something: %+v", got)
		}
	})

	t.Run("a member who is not the owner cannot accept or capture again", func(t *testing.T) {
		preview := f.create(t)
		f.capture(t, preview)
		preview = f.get(t, preview.ID)
		if err := f.service.Accept(ctx, preview.ID, preview.Snapshot.ID, f.other); !errors.Is(err, reviews.ErrForbidden) {
			t.Errorf("accept: error %v, want ErrForbidden", err)
		}
		if err := f.service.Retry(ctx, preview.ID, f.other); !errors.Is(err, reviews.ErrForbidden) {
			t.Errorf("retry: error %v, want ErrForbidden", err)
		}
		if after := f.get(t, preview.ID); after.Live() || after.Snapshot.ID != preview.Snapshot.ID {
			t.Errorf("the review changed: %+v", after.Snapshot)
		}
	})

	t.Run("a removed member is a stranger again", func(t *testing.T) {
		_, err := f.pool.Exec(ctx, `UPDATE members SET removed_at = now() WHERE review_id = $1 AND user_id = $2`, review.ID, f.other)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Get(ctx, review.ID, f.other); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("get: error %v, want ErrNotFound", err)
		}
		if _, err := f.service.Reply(ctx, thread.ID, f.other, "Still here?"); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("reply: error %v, want ErrNotFound", err)
		}
	})

	t.Run("a person's list has the reviews they are a member of", func(t *testing.T) {
		mine, err := f.service.ListFor(ctx, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		if len(mine) != 2 || !mine[0].Owned || !mine[0].CreatedAt.After(mine[1].CreatedAt) || mine[1].ID != review.ID {
			t.Errorf("owner's list = %+v, want both reviews, newest first", mine)
		}
		theirs, err := f.service.ListFor(ctx, f.other)
		if err != nil {
			t.Fatal(err)
		}
		if len(theirs) != 1 || theirs[0].Owned || theirs[0].ID == review.ID {
			t.Errorf("reviewer's list = %+v, want only the review they were not removed from", theirs)
		}
		if none, err := f.service.ListFor(ctx, f.stranger); err != nil || len(none) != 0 {
			t.Errorf("stranger's list = %+v, %v", none, err)
		}
	})
}

func second[T any](_ T, err error) error { return err }
