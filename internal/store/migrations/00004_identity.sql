-- +goose Up

-- A sign-in link sent by email. Only the hash of the secret in the link is
-- kept, so reading this table does not let anyone sign in.
CREATE TABLE login_tokens (
    token_hash   bytea PRIMARY KEY,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- The name the person typed when they asked for the link. It becomes
    -- their display name when they use the link, if they have none yet.
    display_name text,
    -- The page to start a review of once they have signed in, if they asked
    -- for the link by submitting one.
    source_url   text,
    expires_at   timestamptz NOT NULL,
    used_at      timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX login_tokens_expires_at_idx ON login_tokens (expires_at);

-- A signed-in browser. As with login tokens, only a hash is kept.
CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);

CREATE INDEX sessions_user_id_idx ON sessions (user_id);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

-- How many times something has happened in a window of time, for example
-- sign-in links requested for one address in one hour.
CREATE TABLE rate_limits (
    key          text NOT NULL,
    window_start timestamptz NOT NULL,
    count        integer NOT NULL,
    PRIMARY KEY (key, window_start)
);

-- Who may open a review. The owner is a member too.
CREATE TABLE members (
    review_id  uuid NOT NULL REFERENCES reviews (id) ON DELETE CASCADE,
    user_id    uuid NOT NULL REFERENCES users (id),
    role       text NOT NULL CHECK (role IN ('owner', 'reviewer')),
    invited_at timestamptz NOT NULL DEFAULT now(),
    joined_at  timestamptz,
    removed_at timestamptz,
    PRIMARY KEY (review_id, user_id)
);

CREATE INDEX members_user_id_idx ON members (user_id);

INSERT INTO members (review_id, user_id, role, invited_at, joined_at)
SELECT id, owner_id, 'owner', created_at, created_at FROM reviews;

-- +goose Down
DROP TABLE members;
DROP TABLE rate_limits;
DROP TABLE sessions;
DROP TABLE login_tokens;
