package reviews

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

// Resolve marks a thread as settled and records who did it and when. Only
// the thread's author and the review's owner may. Resolving a thread that
// is already resolved changes nothing: the first resolution stands.
func (s *Service) Resolve(ctx context.Context, threadID, userID uuid.UUID) (*Thread, error) {
	return s.settle(ctx, threadID, userID, statusResolved, eventThreadResolved, func(queries *dbgen.Queries) error {
		return queries.ResolveThread(ctx, dbgen.ResolveThreadParams{ID: threadID, ResolvedBy: &userID})
	})
}

// Reopen makes a resolved thread open again. Only the thread's author and
// the review's owner may.
func (s *Service) Reopen(ctx context.Context, threadID, userID uuid.UUID) (*Thread, error) {
	return s.settle(ctx, threadID, userID, "open", eventThreadReopened, func(queries *dbgen.Queries) error {
		return queries.ReopenThread(ctx, threadID)
	})
}

// settle moves a thread to a status for someone allowed to, and returns the
// thread as it now stands.
func (s *Service) settle(
	ctx context.Context, threadID, userID uuid.UUID, status, event string,
	update func(queries *dbgen.Queries) error,
) (*Thread, error) {
	reviewID, err := s.queries.GetThreadReview(ctx, threadID)
	if err != nil {
		return nil, notFoundOr(err, "find thread")
	}

	var result *Thread
	err = s.locked(ctx, reviewID, userID, func(_ pgx.Tx, queries *dbgen.Queries, review *Review) error {
		thread, err := openThread(ctx, queries, review, threadID)
		if err != nil {
			return err
		}
		if userID != thread.AuthorID && userID != review.OwnerID {
			return &ForbiddenError{Reason: "Only the person who started a thread and the owner of the review can resolve or reopen it."}
		}
		if thread.Status != status {
			if err := update(queries); err != nil {
				return fmt.Errorf("set thread %s: %w", status, err)
			}
			err := recordEvent(ctx, queries, reviewID, event, map[string]uuid.UUID{"thread_id": threadID, "user_id": userID})
			if err != nil {
				return err
			}
		}
		result, err = loadThread(ctx, queries, threadID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
