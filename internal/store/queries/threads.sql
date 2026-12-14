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
SELECT sqlc.embed(c), u.display_name AS author_display_name, u.email AS author_email
FROM comments c
JOIN threads t ON t.id = c.thread_id
JOIN users u ON u.id = c.author_id
WHERE t.snapshot_id = $1 AND c.deleted_at IS NULL
ORDER BY c.created_at, c.id;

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
