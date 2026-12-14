-- name: CreateThread :one
INSERT INTO threads (snapshot_id, author_id, selector)
VALUES ($1, $2, $3)
RETURNING *;

-- name: CreateComment :one
INSERT INTO comments (thread_id, author_id, body)
VALUES ($1, $2, $3)
RETURNING *;

-- name: ListThreads :many
SELECT * FROM threads
WHERE snapshot_id = $1
ORDER BY created_at, id;

-- name: ListComments :many
-- Every comment on a snapshot's threads, oldest first, with its author.
-- Deleted comments are included: a deleted first comment still holds its
-- thread's place.
SELECT sqlc.embed(c), u.display_name AS author_display_name, u.email AS author_email
FROM comments c
JOIN threads t ON t.id = c.thread_id
JOIN users u ON u.id = c.author_id
WHERE t.snapshot_id = $1
ORDER BY c.created_at, c.id;

-- name: ListThreadComments :many
-- The comments of one thread, oldest first, deleted ones included.
SELECT sqlc.embed(c), u.display_name AS author_display_name, u.email AS author_email
FROM comments c
JOIN users u ON u.id = c.author_id
WHERE c.thread_id = $1
ORDER BY c.created_at, c.id;

-- name: GetThread :one
SELECT * FROM threads
WHERE id = $1;

-- name: GetThreadReview :one
-- The review a thread belongs to.
SELECT s.review_id
FROM threads t
JOIN snapshots s ON s.id = t.snapshot_id
WHERE t.id = $1;

-- name: GetComment :one
SELECT * FROM comments
WHERE id = $1;

-- name: GetCommentReview :one
-- The review a comment belongs to.
SELECT s.review_id
FROM comments c
JOIN threads t ON t.id = c.thread_id
JOIN snapshots s ON s.id = t.snapshot_id
WHERE c.id = $1;

-- name: UpdateCommentBody :exec
UPDATE comments
SET body = $2, edited_at = now()
WHERE id = $1;

-- name: MarkCommentDeleted :exec
-- The row stays, so that a first comment can keep its thread's place, but
-- what the person wrote is erased.
UPDATE comments
SET body = '', deleted_at = now()
WHERE id = $1;

-- name: CountLiveComments :one
SELECT count(*) FROM comments
WHERE thread_id = $1 AND deleted_at IS NULL;

-- name: DeleteThread :exec
DELETE FROM threads
WHERE id = $1;

-- name: NextEventSeq :one
-- Takes the next event number of a review. The row lock this takes puts the
-- review's events in the order their transactions commit.
UPDATE reviews
SET event_seq = event_seq + 1
WHERE id = $1
RETURNING event_seq;

-- name: CreateEvent :exec
INSERT INTO events (review_id, seq, type, payload)
VALUES ($1, $2, $3, $4);

-- name: ListEvents :many
SELECT * FROM events
WHERE review_id = $1 AND seq > $2
ORDER BY seq;
