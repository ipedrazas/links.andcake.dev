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
	ID        uuid.UUID `json:"id"`
	Target    Target    `json:"target"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	// Comments are in time order; the first is the one the thread was
	// started with.
	Comments []Comment `json:"comments"`
}

// Comment is one message in a thread.
type Comment struct {
	ID        uuid.UUID `json:"id"`
	Author    Author    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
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
const eventThreadCreated = "thread.created"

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
	body := strings.TrimSpace(input.Body)
	switch {
	case body == "":
		return nil, &InvalidInputError{Reason: "Write a comment first."}
	case utf8.RuneCountInString(body) > MaxCommentLength:
		return nil, &InvalidInputError{Reason: fmt.Sprintf("The comment is too long; the limit is %d characters.", MaxCommentLength)}
	}
	if err := input.Target.validate(); err != nil {
		return nil, &InvalidInputError{Reason: err.Error()}
	}
	selector, err := json.Marshal(input.Target)
	if err != nil {
		return nil, fmt.Errorf("encode target: %w", err)
	}

	var created *Thread
	err = s.locked(ctx, reviewID, func(_ pgx.Tx, queries *dbgen.Queries, review *Review) error {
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
		created = &Thread{
			ID:        thread.ID,
			Target:    input.Target,
			Status:    thread.Status,
			CreatedAt: thread.CreatedAt,
			Comments: []Comment{{
				ID:        comment.ID,
				Author:    Author{ID: author.ID, Name: authorName(author.DisplayName, author.Email)},
				Body:      comment.Body,
				CreatedAt: comment.CreatedAt,
			}},
		}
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
// first, each with its comments.
func (s *Service) ListThreads(ctx context.Context, reviewID uuid.UUID) (*Threads, error) {
	review, err := s.Get(ctx, reviewID)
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
		var target Target
		if err := json.Unmarshal(row.Selector, &target); err != nil {
			return nil, fmt.Errorf("thread %s: stored %w", row.ID, err)
		}
		index[row.ID] = len(result.Threads)
		result.Threads = append(result.Threads, Thread{
			ID: row.ID, Target: target, Status: row.Status, CreatedAt: row.CreatedAt, Comments: []Comment{},
		})
	}
	for _, row := range comments {
		i, ok := index[row.Comment.ThreadID]
		if !ok {
			continue // its thread was created after the threads were listed
		}
		result.Threads[i].Comments = append(result.Threads[i].Comments, Comment{
			ID:        row.Comment.ID,
			Author:    Author{ID: row.Comment.AuthorID, Name: authorName(row.AuthorDisplayName, row.AuthorEmail)},
			Body:      row.Comment.Body,
			CreatedAt: row.Comment.CreatedAt,
		})
	}
	return result, nil
}
