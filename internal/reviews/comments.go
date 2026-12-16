package reviews

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

// ErrForbidden is returned when a person asks for a change that is not
// theirs to make, such as editing someone else's comment. The error is a
// *ForbiddenError, which says why.
var ErrForbidden = errors.New("not allowed")

// ForbiddenError explains, in words fit to show a person, why a change is
// not theirs to make. It matches ErrForbidden.
type ForbiddenError struct{ Reason string }

func (e *ForbiddenError) Error() string { return e.Reason }

// Is makes errors.Is(err, ErrForbidden) true for a ForbiddenError.
func (e *ForbiddenError) Is(target error) bool { return target == ErrForbidden }

// Reply adds a comment to the end of a thread and returns the thread as it
// now stands.
func (s *Service) Reply(ctx context.Context, threadID, authorID uuid.UUID, body string) (*Thread, error) {
	body, err := cleanBody(body)
	if err != nil {
		return nil, err
	}
	reviewID, err := s.queries.GetThreadReview(ctx, threadID)
	if err != nil {
		return nil, notFoundOr(err, "find thread")
	}

	var result *Thread
	err = s.locked(ctx, reviewID, authorID, func(_ pgx.Tx, queries *dbgen.Queries, review *Review) error {
		thread, err := openThread(ctx, queries, review, threadID)
		if err != nil {
			return err
		}
		if thread.Status == statusResolved {
			return &InvalidInputError{Reason: "This thread is resolved. It has to be reopened before anyone can reply."}
		}
		comment, err := queries.CreateComment(ctx, dbgen.CreateCommentParams{ThreadID: threadID, AuthorID: authorID, Body: body})
		if err != nil {
			return fmt.Errorf("create comment: %w", err)
		}
		err = recordEvent(ctx, queries, reviewID, eventCommentCreated, map[string]uuid.UUID{
			"thread_id": threadID, "comment_id": comment.ID,
		})
		if err != nil {
			return err
		}
		result, err = loadThread(ctx, queries, threadID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// EditComment replaces the text of a comment, which only its author may do,
// and returns the thread as it now stands.
func (s *Service) EditComment(ctx context.Context, commentID, userID uuid.UUID, body string) (*Thread, error) {
	body, err := cleanBody(body)
	if err != nil {
		return nil, err
	}
	return s.changeComment(ctx, commentID, userID, func(queries *dbgen.Queries, reviewID uuid.UUID, comment dbgen.Comment) error {
		if comment.Body == body {
			return nil // nothing changed, so it is not "edited"
		}
		if err := queries.UpdateCommentBody(ctx, dbgen.UpdateCommentBodyParams{ID: comment.ID, Body: body}); err != nil {
			return fmt.Errorf("update comment: %w", err)
		}
		return recordEvent(ctx, queries, reviewID, eventCommentEdited, map[string]uuid.UUID{
			"thread_id": comment.ThreadID, "comment_id": comment.ID,
		})
	})
}

// DeleteComment deletes a comment, which only its author may do. What they
// wrote is erased. A thread with no comments left is removed with it, and
// then the returned thread is nil; otherwise the thread is returned as it
// now stands. A deleted first comment keeps its place while replies remain.
func (s *Service) DeleteComment(ctx context.Context, commentID, userID uuid.UUID) (*Thread, error) {
	return s.changeComment(ctx, commentID, userID, func(queries *dbgen.Queries, reviewID uuid.UUID, comment dbgen.Comment) error {
		if err := queries.MarkCommentDeleted(ctx, comment.ID); err != nil {
			return fmt.Errorf("delete comment: %w", err)
		}
		err := recordEvent(ctx, queries, reviewID, eventCommentDeleted, map[string]uuid.UUID{
			"thread_id": comment.ThreadID, "comment_id": comment.ID,
		})
		if err != nil {
			return err
		}
		left, err := queries.CountLiveComments(ctx, comment.ThreadID)
		if err != nil {
			return fmt.Errorf("count comments: %w", err)
		}
		if left > 0 {
			return nil
		}
		if err := queries.DeleteThread(ctx, comment.ThreadID); err != nil {
			return fmt.Errorf("delete thread: %w", err)
		}
		return recordEvent(ctx, queries, reviewID, eventThreadDeleted, map[string]uuid.UUID{"thread_id": comment.ThreadID})
	})
}

// changeComment runs change on a comment for its author, holding the
// review's lock, and returns the comment's thread afterwards, or nil if the
// change removed the thread.
func (s *Service) changeComment(
	ctx context.Context, commentID, userID uuid.UUID,
	change func(queries *dbgen.Queries, reviewID uuid.UUID, comment dbgen.Comment) error,
) (*Thread, error) {
	reviewID, err := s.queries.GetCommentReview(ctx, commentID)
	if err != nil {
		return nil, notFoundOr(err, "find comment")
	}

	var result *Thread
	err = s.locked(ctx, reviewID, userID, func(_ pgx.Tx, queries *dbgen.Queries, review *Review) error {
		// Read again under the lock: the comment may have been deleted
		// since it was found.
		comment, err := queries.GetComment(ctx, commentID)
		if err != nil {
			return notFoundOr(err, "get comment")
		}
		if comment.DeletedAt != nil {
			return ErrNotFound
		}
		if _, err := openThread(ctx, queries, review, comment.ThreadID); err != nil {
			return err
		}
		if comment.AuthorID != userID {
			return &ForbiddenError{Reason: "Only the person who wrote a comment can change it."}
		}
		if err := change(queries, reviewID, comment); err != nil {
			return err
		}
		result, err = loadThread(ctx, queries, comment.ThreadID)
		if errors.Is(err, ErrNotFound) {
			result, err = nil, nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// openThread returns a thread that can be changed: it exists and is on the
// snapshot the review shows, which has been accepted. The caller holds the
// review's lock.
func openThread(ctx context.Context, queries *dbgen.Queries, review *Review, threadID uuid.UUID) (dbgen.Thread, error) {
	thread, err := queries.GetThread(ctx, threadID)
	if err != nil {
		return dbgen.Thread{}, notFoundOr(err, "get thread")
	}
	if !review.Live() || review.Snapshot.ID != thread.SnapshotID {
		return dbgen.Thread{}, ErrConflict
	}
	return thread, nil
}

// loadThread reads one thread with its comments.
func loadThread(ctx context.Context, queries *dbgen.Queries, threadID uuid.UUID) (*Thread, error) {
	row, err := queries.GetThreadDetail(ctx, threadID)
	if err != nil {
		return nil, notFoundOr(err, "get thread")
	}
	made, err := threadFrom(row.Thread, row.ResolverDisplayName, row.ResolverEmail)
	if err != nil {
		return nil, err
	}
	thread := &made
	rows, err := queries.ListThreadComments(ctx, threadID)
	if err != nil {
		return nil, fmt.Errorf("list comments: %w", err)
	}
	for i, row := range rows {
		if comment, ok := commentFrom(row.Comment, row.AuthorDisplayName, row.AuthorEmail, i == 0); ok {
			thread.Comments = append(thread.Comments, comment)
		}
	}
	return thread, nil
}

// notFoundOr turns "no rows" into ErrNotFound and wraps any other error.
func notFoundOr(err error, doing string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return fmt.Errorf("%s: %w", doing, err)
}
