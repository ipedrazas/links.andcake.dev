package reviews

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/ipedrazas/links.andcake.dev/internal/capture"
	"github.com/ipedrazas/links.andcake.dev/internal/objectstore"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

// captureTimeout bounds one whole capture: loading, freezing and storing.
const captureTimeout = 2 * time.Minute

// Browser freezes a live page.
type Browser interface {
	Capture(ctx context.Context, pageURL string, opts capture.Options) (*capture.Snapshot, error)
}

// ObjectStore holds snapshot documents and assets.
type ObjectStore interface {
	Put(ctx context.Context, key, contentType string, data []byte) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
}

var _ ObjectStore = (*objectstore.Store)(nil)

// Capturer runs capture jobs: it freezes a snapshot's page and stores the
// result.
type Capturer struct {
	pool    *pgxpool.Pool
	queries *dbgen.Queries
	browser Browser
	store   ObjectStore
	logger  *slog.Logger
}

// NewCapturer returns a capturer.
func NewCapturer(pool *pgxpool.Pool, browser Browser, store ObjectStore, logger *slog.Logger) *Capturer {
	return &Capturer{pool: pool, queries: dbgen.New(pool), browser: browser, store: store, logger: logger}
}

// Run captures the page for one snapshot. Whatever happens, the snapshot ends
// up 'ready' or 'failed' with a reason the owner can read. The returned error
// is for logs; a failed capture is not retried automatically.
func (c *Capturer) Run(ctx context.Context, snapshotID uuid.UUID) error {
	claimed, err := c.queries.MarkSnapshotCapturing(ctx, snapshotID)
	if err != nil {
		return fmt.Errorf("claim snapshot: %w", err)
	}
	if claimed == 0 {
		return nil // already captured, or being captured, by another run
	}

	err = c.capture(ctx, snapshotID)
	if err == nil {
		return nil
	}

	// Record the failure even if ctx is what failed.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	reason := failureReason(err)
	if _, markErr := c.queries.MarkSnapshotFailed(recordCtx, dbgen.MarkSnapshotFailedParams{ID: snapshotID, Error: &reason}); markErr != nil {
		return errors.Join(err, fmt.Errorf("record failure: %w", markErr))
	}
	return err
}

func (c *Capturer) capture(ctx context.Context, snapshotID uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, captureTimeout)
	defer cancel()

	snapshot, err := c.queries.GetSnapshot(ctx, snapshotID)
	if err != nil {
		return fmt.Errorf("get snapshot: %w", err)
	}
	review, err := c.queries.GetReview(ctx, snapshot.ReviewID)
	if err != nil {
		return fmt.Errorf("get review: %w", err)
	}

	frozen, err := c.browser.Capture(ctx, review.SourceUrl, capture.Options{})
	if err != nil {
		return err
	}
	if frozen.Blocked {
		return errBlocked
	}

	if err := c.storeAssets(ctx, snapshotID, frozen.Assets); err != nil {
		return err
	}
	sum := sha256.Sum256(frozen.HTML)
	key := DocumentKey(snapshotID)
	if err := c.store.Put(ctx, key, "text/html; charset=utf-8", frozen.HTML); err != nil {
		return fmt.Errorf("store document: %w", err)
	}

	return pgx.BeginFunc(ctx, c.pool, func(tx pgx.Tx) error {
		queries := c.queries.WithTx(tx)
		hash := hex.EncodeToString(sum[:])
		size := int64(frozen.TotalBytes)
		ready, err := queries.MarkSnapshotReady(ctx, dbgen.MarkSnapshotReadyParams{
			ID:          snapshotID,
			FinalUrl:    &frozen.FinalURL,
			ContentHash: &hash,
			StorageKey:  &key,
			ByteSize:    &size,
			CapturedAt:  &frozen.CapturedAt,
		})
		if err != nil {
			return fmt.Errorf("mark ready: %w", err)
		}
		if ready == 0 {
			return errors.New("snapshot was no longer being captured")
		}
		if title := cleanTitle(frozen.Title); title != "" && review.Title == "" {
			if err := queries.SetReviewTitle(ctx, dbgen.SetReviewTitleParams{ID: review.ID, Title: title}); err != nil {
				return fmt.Errorf("set title: %w", err)
			}
		}
		return nil
	})
}

// storeAssets uploads the assets that are not stored yet and links all of
// them to the snapshot.
func (c *Capturer) storeAssets(ctx context.Context, snapshotID uuid.UUID, assets []*capture.Asset) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for _, asset := range assets {
		group.Go(func() error {
			hash := AssetHash(asset.Name)
			exists, err := c.queries.AssetExists(ctx, hash)
			if err != nil {
				return fmt.Errorf("look up asset: %w", err)
			}
			if !exists {
				// Upload before recording, so a recorded asset always has its
				// bytes. Two captures racing on the same asset write the same
				// content to the same key, which is harmless.
				key := AssetKey(hash)
				if err := c.store.Put(ctx, key, asset.ContentType, asset.Data); err != nil {
					return fmt.Errorf("store asset: %w", err)
				}
				err := c.queries.UpsertAsset(ctx, dbgen.UpsertAssetParams{
					Hash: hash, ContentType: asset.ContentType, ByteSize: int64(asset.Size), StorageKey: key,
				})
				if err != nil {
					return fmt.Errorf("record asset: %w", err)
				}
			}
			err = c.queries.LinkSnapshotAsset(ctx, dbgen.LinkSnapshotAssetParams{SnapshotID: snapshotID, AssetHash: hash})
			if err != nil {
				return fmt.Errorf("link asset: %w", err)
			}
			return nil
		})
	}
	return group.Wait()
}

// DocumentKey is where a snapshot's HTML document lives in object storage.
func DocumentKey(snapshotID uuid.UUID) string {
	return "snapshots/" + snapshotID.String() + "/index.html"
}

// AssetKey is where an asset lives in object storage.
func AssetKey(hash string) string { return "assets/" + hash }

// AssetHash returns the content hash from an asset's file name, which is the
// hash optionally followed by an extension.
func AssetHash(name string) string {
	hash, _, _ := strings.Cut(name, ".")
	return hash
}

var errBlocked = errors.New("the site served a bot check")

// failureReason turns a capture error into a sentence for the review's owner.
// Details stay in the logs.
func failureReason(err error) string {
	var status *capture.StatusError
	switch {
	case errors.Is(err, errBlocked):
		return "The site answered with a bot check instead of the page. Some sites block automated capture."
	case errors.As(err, &status):
		switch status.Code {
		case 401, 403, 429, 503:
			return fmt.Sprintf("The site refused the request (status %d). Some sites block automated capture, and pages behind a login cannot be captured.", status.Code)
		case 404, 410:
			return fmt.Sprintf("There is no page at that address (status %d).", status.Code)
		default:
			return fmt.Sprintf("The site answered with an error (status %d).", status.Code)
		}
	case errors.Is(err, capture.ErrTooLarge):
		return "The page is too large to capture. The limit is 20 MB and 500 files."
	case errors.Is(err, context.DeadlineExceeded):
		return "The page took too long to load."
	case strings.Contains(err.Error(), "net::ERR_"):
		return "The page could not be reached. Check the address is right and publicly available."
	default:
		return "Something went wrong while capturing the page."
	}
}

// cleanTitle makes a page title safe to store: one line, bounded length.
func cleanTitle(title string) string {
	title = strings.Join(strings.Fields(title), " ")
	const limit = 300
	if len(title) > limit {
		title = title[:limit]
		for !utf8.ValidString(title) {
			title = title[:len(title)-1]
		}
	}
	return title
}
