package reviews

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ipedrazas/links.andcake.dev/internal/store/dbgen"
)

// InvalidInputError explains, in words fit to show a person, what is wrong
// with something they submitted.
type InvalidInputError struct{ Reason string }

func (e *InvalidInputError) Error() string { return e.Reason }

// Thread is a conversation about one passage of a snapshot.
type Thread struct {
	ID uuid.UUID `json:"id"`
	// AuthorID is who started the thread. It stays so even if they delete
	// their comment.
	AuthorID uuid.UUID `json:"author_id"`
	Target   Target    `json:"target"`
	Status   string    `json:"status"`
	// Resolved says who resolved the thread and when, if it is resolved.
	Resolved  *Resolution `json:"resolved,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	// Comments are in time order; the first is the one the thread was
	// started with.
	Comments []Comment `json:"comments"`
}

// Resolution is the settling of a thread.
type Resolution struct {
	By Author    `json:"by"`
	At time.Time `json:"at"`
}

// threadFrom turns a stored thread, with the name and email of whoever
// resolved it, into the one people see. Its comments are left to the caller.
func threadFrom(row dbgen.Thread, resolverName, resolverEmail *string) (Thread, error) {
	var target Target
	if err := json.Unmarshal(row.Selector, &target); err != nil {
		return Thread{}, fmt.Errorf("thread %s: stored %w", row.ID, err)
	}
	thread := Thread{
		ID: row.ID, AuthorID: row.AuthorID, Target: target, Status: row.Status,
		CreatedAt: row.CreatedAt, Comments: []Comment{},
	}
	if row.Status == statusResolved && row.ResolvedBy != nil && row.ResolvedAt != nil && resolverEmail != nil {
		thread.Resolved = &Resolution{
			By: Author{ID: *row.ResolvedBy, Name: authorName(resolverName, *resolverEmail)},
			At: *row.ResolvedAt,
		}
	}
	return thread, nil
}

const statusResolved = "resolved"

// Comment is one message in a thread.
type Comment struct {
	ID uuid.UUID `json:"id"`
	// Author is nil for a deleted comment.
	Author    *Author    `json:"author,omitempty"`
	Body      string     `json:"body"`
	CreatedAt time.Time  `json:"created_at"`
	EditedAt  *time.Time `json:"edited_at,omitempty"`
	// Deleted marks the place of a thread's first comment after its author
	// deleted it while there were replies. Other deleted comments are not
	// listed at all.
	Deleted bool `json:"deleted,omitempty"`
}

// commentFrom turns a stored comment into the one people see. It reports
// false for a comment that should not be listed: a deleted one, unless it
// is the first of its thread, which keeps its place.
func commentFrom(row dbgen.Comment, displayName *string, email string, first bool) (Comment, bool) {
	if row.DeletedAt != nil {
		return Comment{ID: row.ID, CreatedAt: row.CreatedAt, Deleted: true}, first
	}
	return Comment{
		ID:        row.ID,
		Author:    &Author{ID: row.AuthorID, Name: authorName(displayName, email)},
		Body:      row.Body,
		CreatedAt: row.CreatedAt,
		EditedAt:  row.EditedAt,
	}, true
}

// cleanBody checks the text of a comment and returns it as it will be stored.
func cleanBody(body string) (string, error) {
	body = strings.TrimSpace(body)
	switch {
	case body == "":
		return "", &InvalidInputError{Reason: "Write a comment first."}
	case utf8.RuneCountInString(body) > MaxCommentLength:
		return "", &InvalidInputError{Reason: fmt.Sprintf("The comment is too long; the limit is %d characters.", MaxCommentLength)}
	}
	return body, nil
}

// Author is what other people in a review see of a person.
type Author struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// authorName is the name shown for a user: the one they chose or, until
// they choose one, the part of their email address before the @. The full
// address is not shown to other people.
func authorName(displayName *string, email string) string {
	if displayName != nil && strings.TrimSpace(*displayName) != "" {
		return *displayName
	}
	name, _, _ := strings.Cut(email, "@")
	return name
}

// Event types written to the events table.
const (
	eventThreadCreated  = "thread.created"
	eventThreadDeleted  = "thread.deleted"
	eventThreadResolved = "thread.resolved"
	eventThreadReopened = "thread.reopened"
	eventCommentCreated = "comment.created"
	eventCommentEdited  = "comment.edited"
	eventCommentDeleted = "comment.deleted"
)

// recordEvent appends an event to a review's history. It must run in the
// same transaction as the change it describes.
func recordEvent(ctx context.Context, queries *dbgen.Queries, reviewID uuid.UUID, eventType string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	seq, err := queries.NextEventSeq(ctx, reviewID)
	if err != nil {
		return fmt.Errorf("number event: %w", err)
	}
	err = queries.CreateEvent(ctx, dbgen.CreateEventParams{ReviewID: reviewID, Seq: seq, Type: eventType, Payload: data})
	if err != nil {
		return fmt.Errorf("record event: %w", err)
	}
	return nil
}

// NewThread is what a person submits to start a thread.
type NewThread struct {
	// SnapshotID is the snapshot the person was reading. The selection only
	// means something on that snapshot.
	SnapshotID uuid.UUID
	Target     Target
	Body       string
}

// CreateThread starts a thread on a passage of the review's snapshot, with
// its first comment. The review must be live: until its owner accepts a
// snapshot there is nothing to comment on.
func (s *Service) CreateThread(ctx context.Context, reviewID, authorID uuid.UUID, input NewThread) (*Thread, error) {
	body, err := cleanBody(input.Body)
	if err != nil {
		return nil, err
	}
	if err := input.Target.validate(); err != nil {
		return nil, &InvalidInputError{Reason: err.Error()}
	}
	selector, err := json.Marshal(input.Target)
	if err != nil {
		return nil, fmt.Errorf("encode target: %w", err)
	}

	var created *Thread
	err = s.locked(ctx, reviewID, authorID, func(_ pgx.Tx, queries *dbgen.Queries, review *Review) error {
		if !review.Live() || review.Snapshot.ID != input.SnapshotID {
			return ErrConflict
		}
		author, err := queries.GetUser(ctx, authorID)
		if err != nil {
			return fmt.Errorf("get author: %w", err)
		}
		thread, err := queries.CreateThread(ctx, dbgen.CreateThreadParams{
			SnapshotID: review.Snapshot.ID, AuthorID: authorID, Selector: selector,
		})
		if err != nil {
			return fmt.Errorf("create thread: %w", err)
		}
		comment, err := queries.CreateComment(ctx, dbgen.CreateCommentParams{ThreadID: thread.ID, AuthorID: authorID, Body: body})
		if err != nil {
			return fmt.Errorf("create comment: %w", err)
		}
		err = recordEvent(ctx, queries, reviewID, eventThreadCreated, map[string]uuid.UUID{
			"thread_id": thread.ID, "comment_id": comment.ID,
		})
		if err != nil {
			return err
		}
		first, _ := commentFrom(comment, author.DisplayName, author.Email, true)
		made, err := threadFrom(thread, nil, nil)
		if err != nil {
			return err
		}
		made.Comments = []Comment{first}
		created = &made
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// Threads is the conversation on one snapshot.
type Threads struct {
	SnapshotID uuid.UUID `json:"snapshot_id"`
	Threads    []Thread  `json:"threads"`
}

// ListThreads returns the threads on the review's current snapshot, oldest
// first, each with its comments, for a member of the review.
func (s *Service) ListThreads(ctx context.Context, reviewID, userID uuid.UUID) (*Threads, error) {
	review, err := s.Get(ctx, reviewID, userID)
	if err != nil {
		return nil, err
	}
	rows, err := s.queries.ListThreads(ctx, review.Snapshot.ID)
	if err != nil {
		return nil, fmt.Errorf("list threads: %w", err)
	}
	comments, err := s.queries.ListComments(ctx, review.Snapshot.ID)
	if err != nil {
		return nil, fmt.Errorf("list comments: %w", err)
	}

	result := &Threads{SnapshotID: review.Snapshot.ID, Threads: make([]Thread, 0, len(rows))}
	index := make(map[uuid.UUID]int, len(rows))
	for _, row := range rows {
		thread, err := threadFrom(row.Thread, row.ResolverDisplayName, row.ResolverEmail)
		if err != nil {
			return nil, err
		}
		index[thread.ID] = len(result.Threads)
		result.Threads = append(result.Threads, thread)
	}
	seen := make(map[uuid.UUID]int, len(rows))
	for _, row := range comments {
		i, ok := index[row.Comment.ThreadID]
		if !ok {
			continue // its thread was created after the threads were listed
		}
		// Seen is counted apart from Comments because deleted replies are
		// seen but not listed.
		first := seen[row.Comment.ThreadID] == 0
		seen[row.Comment.ThreadID]++
		if comment, ok := commentFrom(row.Comment, row.AuthorDisplayName, row.AuthorEmail, first); ok {
			result.Threads[i].Comments = append(result.Threads[i].Comments, comment)
		}
	}
	return result, nil
}
