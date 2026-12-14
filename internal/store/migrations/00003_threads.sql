-- +goose Up

-- The last event number given out for this review. Events of one review are
-- numbered 1, 2, 3… with no gaps, so a reader can tell it has missed none.
ALTER TABLE reviews ADD COLUMN event_seq bigint NOT NULL DEFAULT 0;

-- A thread is a conversation attached to a passage of one snapshot.
CREATE TABLE threads (
    id          uuid PRIMARY KEY DEFAULT uuidv7(),
    snapshot_id uuid NOT NULL REFERENCES snapshots (id) ON DELETE CASCADE,
    author_id   uuid NOT NULL REFERENCES users (id),
    -- A W3C Web Annotation target: a text quote selector and a text
    -- position selector for the passage.
    selector    jsonb NOT NULL,
    status      text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved')),
    resolved_by uuid REFERENCES users (id),
    resolved_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX threads_snapshot_id_idx ON threads (snapshot_id, created_at);

-- The first comment of a thread is the one made with the selection; the
-- rest are replies.
CREATE TABLE comments (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    thread_id  uuid NOT NULL REFERENCES threads (id) ON DELETE CASCADE,
    author_id  uuid NOT NULL REFERENCES users (id),
    body       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    edited_at  timestamptz,
    deleted_at timestamptz
);

CREATE INDEX comments_thread_id_idx ON comments (thread_id, created_at);

-- One row per change to a review's threads and comments, written in the same
-- transaction as the change.
CREATE TABLE events (
    review_id  uuid NOT NULL REFERENCES reviews (id) ON DELETE CASCADE,
    seq        bigint NOT NULL,
    type       text NOT NULL,
    payload    jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (review_id, seq)
);

-- +goose Down
DROP TABLE events;
DROP TABLE comments;
DROP TABLE threads;
ALTER TABLE reviews DROP COLUMN event_seq;
