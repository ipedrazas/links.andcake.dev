//go:build integration

package reviews_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/ipedrazas/links.andcake.dev/internal/reviews"
	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

// thread starts a thread as the review's owner.
func (f *fixture) thread(t *testing.T, review *reviews.Review, body string) *reviews.Thread {
	t.Helper()
	thread, err := f.service.CreateThread(t.Context(), review.ID, f.owner, reviews.NewThread{
		SnapshotID: review.Snapshot.ID, Target: passage("a passage", 10), Body: body,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	return thread
}

func (f *fixture) reply(t *testing.T, thread *reviews.Thread, author uuid.UUID, body string) *reviews.Thread {
	t.Helper()
	updated, err := f.service.Reply(t.Context(), thread.ID, author, body)
	if err != nil {
		t.Fatalf("Reply: %v", err)
	}
	return updated
}

// listed returns the review's threads as a fresh read shows them.
func (f *fixture) listed(t *testing.T, review *reviews.Review) []reviews.Thread {
	t.Helper()
	threads, err := f.service.ListThreads(t.Context(), review.ID, f.owner)
	if err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	return threads.Threads
}

func (f *fixture) eventTypes(t *testing.T, review *reviews.Review) string {
	t.Helper()
	events, err := f.queries.ListEvents(t.Context(), dbgen.ListEventsParams{ReviewID: review.ID, Seq: 0})
	if err != nil {
		t.Fatal(err)
	}
	types := make([]string, len(events))
	for i, event := range events {
		if event.Seq != int64(i+1) {
			t.Errorf("event %d has number %d", i, event.Seq)
		}
		types[i] = event.Type
	}
	return strings.Join(types, " ")
}

func bodies(thread reviews.Thread) string {
	parts := make([]string, len(thread.Comments))
	for i, comment := range thread.Comments {
		parts[i] = comment.Body
		if comment.Deleted {
			parts[i] = "(deleted)"
		}
	}
	return strings.Join(parts, " | ")
}

func TestReplies(t *testing.T) {
	f := setup(t)
	review := f.liveReview(t)
	thread := f.thread(t, review, "First.")

	f.reply(t, thread, f.other, "  Second, from someone else.  ")
	updated := f.reply(t, thread, f.owner, "Third.")

	const want = "First. | Second, from someone else. | Third."
	if got := bodies(*updated); got != want {
		t.Errorf("returned thread = %q, want %q", got, want)
	}
	listed := f.listed(t, review)
	if len(listed) != 1 || bodies(listed[0]) != want {
		t.Fatalf("listed = %+v, want one thread %q", listed, want)
	}
	if second := listed[0].Comments[1]; second.Author.ID != f.other || second.Author.Name != "Reviewer" || second.EditedAt != nil {
		t.Errorf("second comment = %+v", second)
	}
	if got := f.eventTypes(t, review); got != "thread.created comment.created comment.created" {
		t.Errorf("events = %q", got)
	}

	t.Run("what cannot be saved", func(t *testing.T) {
		var invalid *reviews.InvalidInputError
		if _, err := f.service.Reply(t.Context(), thread.ID, f.owner, " \n "); !errors.As(err, &invalid) {
			t.Errorf("empty reply: error = %v, want InvalidInputError", err)
		}
		long := strings.Repeat("é", reviews.MaxCommentLength+1)
		if _, err := f.service.Reply(t.Context(), thread.ID, f.owner, long); !errors.As(err, &invalid) {
			t.Errorf("long reply: error = %v, want InvalidInputError", err)
		}
		if _, err := f.service.Reply(t.Context(), uuid.New(), f.owner, "Hello"); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("unknown thread: error = %v, want ErrNotFound", err)
		}
		if got := bodies(f.listed(t, review)[0]); got != want {
			t.Errorf("refused replies changed the thread to %q", got)
		}
	})
}

func TestEditComment(t *testing.T) {
	f := setup(t)
	review := f.liveReview(t)
	thread := f.thread(t, review, "First.")
	thread = f.reply(t, thread, f.other, "A reply.")
	first, reply := thread.Comments[0], thread.Comments[1]

	t.Run("an author edits their own comment and it shows as edited", func(t *testing.T) {
		updated, err := f.service.EditComment(t.Context(), reply.ID, f.other, "  A better reply. ")
		if err != nil {
			t.Fatalf("EditComment: %v", err)
		}
		if got := bodies(*updated); got != "First. | A better reply." {
			t.Errorf("returned thread = %q", got)
		}
		got := f.listed(t, review)[0].Comments
		if got[1].Body != "A better reply." || got[1].EditedAt == nil {
			t.Errorf("edited comment = %+v", got[1])
		}
		if got[0].EditedAt != nil {
			t.Errorf("the other comment shows as edited: %+v", got[0])
		}
	})

	t.Run("saving the same text is not an edit", func(t *testing.T) {
		before := f.eventTypes(t, review)
		if _, err := f.service.EditComment(t.Context(), first.ID, f.owner, "First."); err != nil {
			t.Fatalf("EditComment: %v", err)
		}
		if got := f.listed(t, review)[0].Comments[0]; got.EditedAt != nil {
			t.Errorf("comment shows as edited: %+v", got)
		}
		if after := f.eventTypes(t, review); after != before {
			t.Errorf("events went from %q to %q", before, after)
		}
	})

	t.Run("what is refused", func(t *testing.T) {
		before := f.eventTypes(t, review)
		var invalid *reviews.InvalidInputError
		if _, err := f.service.EditComment(t.Context(), first.ID, f.other, "Hijacked."); !errors.Is(err, reviews.ErrForbidden) {
			t.Errorf("someone else's comment: error = %v, want ErrForbidden", err)
		}
		if _, err := f.service.EditComment(t.Context(), first.ID, f.owner, "  "); !errors.As(err, &invalid) {
			t.Errorf("empty text: error = %v, want InvalidInputError", err)
		}
		if _, err := f.service.EditComment(t.Context(), uuid.New(), f.owner, "Hello"); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("unknown comment: error = %v, want ErrNotFound", err)
		}
		if got := bodies(f.listed(t, review)[0]); got != "First. | A better reply." {
			t.Errorf("refused edits changed the thread to %q", got)
		}
		if after := f.eventTypes(t, review); after != before {
			t.Errorf("refused edits were recorded: events went from %q to %q", before, after)
		}
	})

	if got := f.eventTypes(t, review); got != "thread.created comment.created comment.edited" {
		t.Errorf("events = %q", got)
	}
}

func TestDeleteComment(t *testing.T) {
	f := setup(t)
	review := f.liveReview(t)

	t.Run("someone else's comment cannot be deleted", func(t *testing.T) {
		thread := f.thread(t, review, "Mine.")
		if _, err := f.service.DeleteComment(t.Context(), thread.Comments[0].ID, f.other); !errors.Is(err, reviews.ErrForbidden) {
			t.Errorf("error = %v, want ErrForbidden", err)
		}
		if _, err := f.service.DeleteComment(t.Context(), uuid.New(), f.owner); !errors.Is(err, reviews.ErrNotFound) {
			t.Errorf("unknown comment: error = %v, want ErrNotFound", err)
		}
		if got := f.listed(t, review); len(got) != 1 || bodies(got[0]) != "Mine." {
			t.Errorf("threads = %+v", got)
		}
	})

	t.Run("a first comment with no replies takes its thread with it", func(t *testing.T) {
		lonely := f.liveReview(t)
		thread := f.thread(t, lonely, "Never mind.")
		left, err := f.service.DeleteComment(t.Context(), thread.Comments[0].ID, f.owner)
		if err != nil {
			t.Fatalf("DeleteComment: %v", err)
		}
		if left != nil {
			t.Errorf("returned thread = %+v, want none", left)
		}
		if got := f.listed(t, lonely); len(got) != 0 {
			t.Errorf("threads = %+v, want none", got)
		}
		if got := f.eventTypes(t, lonely); got != "thread.created comment.deleted thread.deleted" {
			t.Errorf("events = %q", got)
		}
	})

	t.Run("a first comment with replies leaves a placeholder", func(t *testing.T) {
		busy := f.liveReview(t)
		thread := f.thread(t, busy, "A secret I regret.")
		thread = f.reply(t, thread, f.other, "Reply one.")
		thread = f.reply(t, thread, f.owner, "Reply two.")

		left, err := f.service.DeleteComment(t.Context(), thread.Comments[0].ID, f.owner)
		if err != nil {
			t.Fatalf("DeleteComment: %v", err)
		}
		const want = "(deleted) | Reply one. | Reply two."
		if left == nil || bodies(*left) != want {
			t.Fatalf("returned thread = %+v, want %q", left, want)
		}
		listed := f.listed(t, busy)
		if len(listed) != 1 || bodies(listed[0]) != want {
			t.Fatalf("listed = %+v, want %q", listed, want)
		}
		if placeholder := listed[0].Comments[0]; placeholder.Author != nil || placeholder.Body != "" {
			t.Errorf("placeholder still says who or what: %+v", placeholder)
		}
		// What the person wrote is gone from the database, not only hidden.
		stored, err := f.queries.GetComment(t.Context(), thread.Comments[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Body != "" || stored.DeletedAt == nil {
			t.Errorf("stored comment = %+v", stored)
		}

		t.Run("a deleted comment cannot be changed again", func(t *testing.T) {
			if _, err := f.service.EditComment(t.Context(), thread.Comments[0].ID, f.owner, "Back."); !errors.Is(err, reviews.ErrNotFound) {
				t.Errorf("edit: error = %v, want ErrNotFound", err)
			}
			if _, err := f.service.DeleteComment(t.Context(), thread.Comments[0].ID, f.owner); !errors.Is(err, reviews.ErrNotFound) {
				t.Errorf("delete: error = %v, want ErrNotFound", err)
			}
		})

		t.Run("a deleted reply is simply gone", func(t *testing.T) {
			left, err := f.service.DeleteComment(t.Context(), thread.Comments[1].ID, f.other)
			if err != nil {
				t.Fatalf("DeleteComment: %v", err)
			}
			if left == nil || bodies(*left) != "(deleted) | Reply two." {
				t.Errorf("returned thread = %+v", left)
			}
			if got := f.listed(t, busy); len(got) != 1 || bodies(got[0]) != "(deleted) | Reply two." {
				t.Errorf("listed = %+v", got)
			}
		})

		t.Run("the thread goes with its last comment", func(t *testing.T) {
			left, err := f.service.DeleteComment(t.Context(), thread.Comments[2].ID, f.owner)
			if err != nil {
				t.Fatalf("DeleteComment: %v", err)
			}
			if left != nil {
				t.Errorf("returned thread = %+v, want none", left)
			}
			if got := f.listed(t, busy); len(got) != 0 {
				t.Errorf("threads = %+v, want none", got)
			}
			const events = "thread.created comment.created comment.created comment.deleted comment.deleted comment.deleted thread.deleted"
			if got := f.eventTypes(t, busy); got != events {
				t.Errorf("events = %q", got)
			}
			if _, err := f.service.Reply(t.Context(), thread.ID, f.owner, "Hello?"); !errors.Is(err, reviews.ErrNotFound) {
				t.Errorf("reply to a deleted thread: error = %v, want ErrNotFound", err)
			}
		})
	})
}
