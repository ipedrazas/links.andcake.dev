-- name: CreateUser :one
INSERT INTO users (email, display_name)
VALUES ($1, $2)
RETURNING *;

-- name: GetUserByEmail :one
SELECT * FROM users
WHERE email = $1;

-- name: UpsertUser :one
-- Returns the user with this email, creating it if needed.
INSERT INTO users (email, display_name)
VALUES ($1, $2)
ON CONFLICT (email) DO UPDATE SET email = users.email
RETURNING *;

-- name: GetUser :one
SELECT * FROM users
WHERE id = $1;

-- name: SetDisplayNameIfNone :one
-- Gives a user a display name unless they already have one.
UPDATE users
SET display_name = coalesce(nullif(btrim(display_name), ''), sqlc.narg(display_name))
WHERE id = $1
RETURNING *;
