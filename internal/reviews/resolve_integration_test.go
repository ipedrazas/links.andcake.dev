//go:build integration

package reviews_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
)

// threadBy starts a thread on a review as the given user.
func (f *fixture) threadBy(t *testing.T, review *reviews.Review, author uuid.UUID) *reviews.Thread {
	t.Helper()
	thread, err := f.service.CreateThread(t.Context(), review.ID, author, reviews.NewThread{
		SnapshotID: review.Snapshot.ID, Target: passage("a passage", 10), Body: "A comment.",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	return thread
}

func TestResolveAndReopen(t *testing.T) {
	f := setup(t)
	// The review belongs to f.owner; f.other is a reviewer on it.
	review := f.liveReview(t)

	t.Run("a new thread is open", func(t *testing.T) {
		thread := f.threadBy(t, review, f.other)
		if thread.Status != "open" || thread.Resolved != nil || thread.AuthorID != f.other {
			t.Errorf("thread = %+v", thread)
		}
	})

	t.Run("the thread's author resolves and reopens", func(t *testing.T) {
		mine := f.liveReview(t)
		thread := f.threadBy(t, mine, f.other)
		before := time.Now().Add(-time.Minute)

		resolved, err := f.service.Resolve(t.Context(), thread.ID, f.other)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		check := func(t *testing.T, got reviews.Thread) {
			t.Helper()
			if got.Status != "resolved" || got.Resolved == nil {
				t.Fatalf("thread = %+v, want it resolved", got)
			}
			if got.Resolved.By.ID != f.other || got.Resolved.By.Name != "Reviewer" || got.Resolved.At.Before(before) {
				t.Errorf("resolution = %+v", got.Resolved)
			}
			if len(got.Comments) != 1 || got.Comments[0].Body != "A comment." {
				t.Errorf("comments = %+v", got.Comments)
			}
		}
		check(t, *resolved)
		check(t, f.listed(t, mine)[0])

		reopened, err := f.service.Reopen(t.Context(), thread.ID, f.other)
		if err != nil {
			t.Fatalf("Reopen: %v", err)
		}
		if reopened.Status != "open" || reopened.Resolved != nil {
			t.Errorf("reopened thread = %+v", reopened)
		}
		if got := f.listed(t, mine)[0]; got.Status != "open" || got.Resolved != nil {
			t.Errorf("listed thread = %+v", got)
		}
		if got := f.eventTypes(t, mine); got != "thread.created thread.resolved thread.reopened" {
			t.Errorf("events = %q", got)
		}
	})

	t.Run("the review's owner resolves and reopens someone else's thread", func(t *testing.T) {
		thread := f.threadBy(t, review, f.other)
		resolved, err := f.service.Resolve(t.Context(), thread.ID, f.owner)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if resolved.Resolved == nil || resolved.Resolved.By.ID != f.owner || resolved.Resolved.By.Name != "Developer" {
			t.Errorf("resolution = %+v", resolved.Resolved)
		}
		if _, err := f.service.Reopen(t.Context(), thread.ID, f.owner); err != nil {
			t.Fatalf("Reopen: %v", err)
		}
	})

	t.Run("another reviewer can do neither", func(t *testing.T) {
		theirs := f.liveReview(t)
		thread := f.threadBy(t, theirs, f.owner) // f.other neither wrote it nor owns the review
		var forbidden *reviews.ForbiddenError
		if _, err := f.service.Resolve(t.Context(), thread.ID, f.other); !errors.As(err, &forbidden) || !errors.Is(err, reviews.ErrForbidden) {
			t.Errorf("resolve: error = %v, want ErrForbidden", err)
		}
		if got := f.listed(t, theirs)[0]; got.Status != "open" {
			t.Errorf("thread = %+v, want it still open", got)
		}
		if _, err := f.service.Resolve(t.Context(), thread.ID, f.owner); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if _, err := f.service.Reopen(t.Context(), thread.ID, f.other); !errors.Is(err, reviews.ErrForbidden) {
			t.Errorf("reopen: error = %v, want ErrForbidden", err)
		}
		if got := f.listed(t, theirs)[0]; got.Status != "resolved" {
			t.Errorf("thread = %+v, want it still resolved", got)
		}
		if got := f.eventTypes(t, theirs); got != "thread.created thread.resolved" {
			t.Errorf("refused requests were recorded: events = %q", got)
		}
	})

	t.Run("doing it twice changes nothing", func(t *testing.T) {
		twice := f.liveReview(t)
		thread := f.threadBy(t, twice, f.other)
		first, err := f.service.Resolve(t.Context(), thread.ID, f.other)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		again, err := f.service.Resolve(t.Context(), thread.ID, f.owner)
		if err != nil {
			t.Fatalf("Resolve again: %v", err)
		}
		if again.Resolved == nil || again.Resolved.By.ID != f.other || !again.Resolved.At.Equal(first.Resolved.At) {
			t.Errorf("second resolution replaced the first: %+v, was %+v", again.Resolved, first.Resolved)
		}
		for range 2 {
			if _, err := f.service.Reopen(t.Context(), thread.ID, f.owner); err != nil {
				t.Fatalf("Reopen: %v", err)
			}
		}
		if got := f.eventTypes(t, twice); got != "thread.created thread.resolved thread.reopened" {
			t.Errorf("events = %q", got)
		}
	})

	t.Run("a resolved thread takes no replies until it is reopened", func(t *testing.T) {
		quiet := f.liveReview(t)
		thread := f.threadBy(t, quiet, f.owner)
		if _, err := f.service.Resolve(t.Context(), thread.ID, f.owner); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		var invalid *reviews.InvalidInputError
		if _, err := f.service.Reply(t.Context(), thread.ID, f.other, "One more thing."); !errors.As(err, &invalid) {
			t.Errorf("reply: error = %v, want InvalidInputError", err)
		}
		// Its author can still correct what they wrote.
		edited, err := f.service.EditComment(t.Context(), thread.Comments[0].ID, f.owner, "A corrected comment.")
		if err != nil {
			t.Fatalf("EditComment: %v", err)
		}
		if edited.Status != "resolved" || edited.Resolved == nil {
			t.Errorf("an edit changed the resolution: %+v", edited)
		}
		if _, err := f.service.Reopen(t.Context(), thread.ID, f.owner); err != nil {
			t.Fatalf("Reopen: %v", err)
		}
		if _, err := f.service.Reply(t.Context(), thread.ID, f.other, "One more thing."); err != nil {
			t.Errorf("reply after reopening: %v", err)
		}
	})

	t.Run("a thread that does not exist", func(t *testing.T) {
		if _, err := f.service.Resolve(t.Context(), uuid.New(), f.owner); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("resolve: error = %v, want ErrNotFound", err)
		}
		if _, err := f.service.Reopen(t.Context(), uuid.New(), f.owner); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("reopen: error = %v, want ErrNotFound", err)
		}
	})
}
