// Package reviews holds the core behaviour of the app: creating a review
// from a URL and turning its page into a stored snapshot.
package reviews

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ipedrazas/links.andcake.dev/internal/netguard"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

// ErrNotFound is returned when a review or snapshot does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when a review is not in a state that allows the
// requested change, for example accepting a snapshot that has since been
// replaced.
var ErrConflict = errors.New("the review has changed")

// InvalidURLError explains, in words fit to show a person, why a URL cannot
// be captured.
type InvalidURLError struct{ Reason string }

func (e *InvalidURLError) Error() string { return e.Reason }

// CaptureEnqueuer schedules the capture of a snapshot as part of a database
// transaction, so a review never exists without its capture job.
type CaptureEnqueuer interface {
	EnqueueCapture(ctx context.Context, tx pgx.Tx, snapshotID uuid.UUID) error
}

// Service creates and reads reviews.
type Service struct {
	pool    *pgxpool.Pool
	queries *dbgen.Queries
	queue   CaptureEnqueuer
}

// NewService returns a review service.
func NewService(pool *pgxpool.Pool, queue CaptureEnqueuer) *Service {
	return &Service{pool: pool, queries: dbgen.New(pool), queue: queue}
}

// Review is a review together with the snapshot it currently shows.
type Review struct {
	dbgen.Review
	Snapshot dbgen.Snapshot
}

// Live reports whether the review is open for comments, which it is once its
// owner has accepted a snapshot. Until then only the owner sees a preview.
func (r *Review) Live() bool { return r.Snapshot.AcceptedAt != nil }

// CanRetry reports whether the owner may ask for a fresh capture: the last
// one has finished, well or badly, and has not been accepted.
func (r *Review) CanRetry() bool {
	finished := r.Snapshot.Status == "ready" || r.Snapshot.Status == "failed"
	return finished && !r.Live()
}

// Create starts a review of the page at rawURL and schedules its capture.
func (s *Service) Create(ctx context.Context, ownerID uuid.UUID, rawURL string) (*Review, error) {
	pageURL, err := netguard.CheckURL(rawURL)
	if err != nil {
		return nil, &InvalidURLError{Reason: err.Error()}
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	queries := s.queries.WithTx(tx)

	review, err := queries.CreateReview(ctx, dbgen.CreateReviewParams{OwnerID: ownerID, SourceUrl: pageURL.String()})
	if err != nil {
		return nil, fmt.Errorf("create review: %w", err)
	}
	snapshot, err := queries.CreateSnapshot(ctx, review.ID)
	if err != nil {
		return nil, fmt.Errorf("create snapshot: %w", err)
	}
	if err := queries.SetReviewCurrentSnapshot(ctx, dbgen.SetReviewCurrentSnapshotParams{ID: review.ID, CurrentSnapshotID: &snapshot.ID}); err != nil {
		return nil, fmt.Errorf("set current snapshot: %w", err)
	}
	review.CurrentSnapshotID = &snapshot.ID
	if err := s.queue.EnqueueCapture(ctx, tx, snapshot.ID); err != nil {
		return nil, fmt.Errorf("enqueue capture: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return &Review{Review: review, Snapshot: snapshot}, nil
}

// Get returns a review and its current snapshot.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Review, error) {
	review, err := s.queries.GetReview(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get review: %w", err)
	}
	if review.CurrentSnapshotID == nil {
		return nil, ErrNotFound
	}
	snapshot, err := s.queries.GetSnapshot(ctx, *review.CurrentSnapshotID)
	if err != nil {
		return nil, fmt.Errorf("get snapshot: %w", err)
	}
	return &Review{Review: review, Snapshot: snapshot}, nil
}

// locked runs fn in a transaction that holds a lock on the review, so that
// accepting and retrying cannot interleave.
func (s *Service) locked(ctx context.Context, reviewID uuid.UUID, fn func(tx pgx.Tx, queries *dbgen.Queries, review *Review) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		queries := s.queries.WithTx(tx)
		row, err := queries.GetReviewForUpdate(ctx, reviewID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.CurrentSnapshotID == nil) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock review: %w", err)
		}
		snapshot, err := queries.GetSnapshot(ctx, *row.CurrentSnapshotID)
		if err != nil {
			return fmt.Errorf("get snapshot: %w", err)
		}
		return fn(tx, queries, &Review{Review: row, Snapshot: snapshot})
	})
}

// Accept makes the review live with the given snapshot, which must be the
// one the review currently shows: the owner accepts what they were looking
// at, not whatever has replaced it since. Accepting twice is harmless.
func (s *Service) Accept(ctx context.Context, reviewID, snapshotID uuid.UUID) error {
	return s.locked(ctx, reviewID, func(_ pgx.Tx, queries *dbgen.Queries, review *Review) error {
		if review.Snapshot.ID != snapshotID || review.Snapshot.Status != "ready" {
			return ErrConflict
		}
		if review.Live() {
			return nil
		}
		if _, err := queries.AcceptSnapshot(ctx, snapshotID); err != nil {
			return fmt.Errorf("accept snapshot: %w", err)
		}
		return nil
	})
}

// Retry sets aside the review's current snapshot, whether it failed or the
// owner did not like it, and schedules a fresh capture. The old snapshot is
// kept for the acceptance-rate metric but is no longer shown.
func (s *Service) Retry(ctx context.Context, reviewID uuid.UUID) error {
	return s.locked(ctx, reviewID, func(tx pgx.Tx, queries *dbgen.Queries, review *Review) error {
		if !review.CanRetry() {
			return ErrConflict
		}
		snapshot, err := queries.CreateSnapshot(ctx, reviewID)
		if err != nil {
			return fmt.Errorf("create snapshot: %w", err)
		}
		if err := queries.SetReviewCurrentSnapshot(ctx, dbgen.SetReviewCurrentSnapshotParams{ID: reviewID, CurrentSnapshotID: &snapshot.ID}); err != nil {
			return fmt.Errorf("set current snapshot: %w", err)
		}
		if err := s.queue.EnqueueCapture(ctx, tx, snapshot.ID); err != nil {
			return fmt.Errorf("enqueue capture: %w", err)
		}
		return nil
	})
}

// Account is a person who can act in the app.
type Account struct {
	ID   uuid.UUID
	Name string
}

// DevUsers returns the stand-in users the app runs with until sign-in
// exists (phase 8 of the plan removes this). The first is the default; the
// second is there so that "only your own comments" can be tried out.
func DevUsers(ctx context.Context, pool *pgxpool.Pool) ([]Account, error) {
	queries := dbgen.New(pool)
	var accounts []Account
	for _, user := range []struct{ email, name string }{
		{"dev@localhost", "Developer"},
		{"reviewer@localhost", "Reviewer"},
	} {
		row, err := queries.UpsertUser(ctx, dbgen.UpsertUserParams{Email: user.email, DisplayName: &user.name})
		if err != nil {
			return nil, fmt.Errorf("create development user: %w", err)
		}
		accounts = append(accounts, Account{ID: row.ID, Name: user.name})
	}
	return accounts, nil
}
