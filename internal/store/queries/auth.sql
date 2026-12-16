-- name: CreateLoginToken :exec
INSERT INTO login_tokens (token_hash, user_id, display_name, source_url, expires_at)
VALUES ($1, $2, $3, $4, now() + sqlc.arg(lifetime)::interval);

-- name: GetUsableLoginToken :one
-- A link that would still work, with the address it signs in.
SELECT t.*, u.email
FROM login_tokens t
JOIN users u ON u.id = t.user_id
WHERE t.token_hash = $1
  AND t.used_at IS NULL
  AND t.expires_at > now()
  AND u.disabled_at IS NULL;

-- name: UseLoginToken :one
-- Marks a link as used and returns it, or returns nothing if it cannot be
-- used: unknown, used before, or expired. One statement, so two requests
-- with the same link cannot both succeed.
UPDATE login_tokens
SET used_at = now()
WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now()
RETURNING *;

-- name: DeleteOldLoginTokens :execrows
DELETE FROM login_tokens
WHERE expires_at < now() - interval '1 day';

-- name: CreateSession :exec
INSERT INTO sessions (token_hash, user_id, expires_at)
VALUES ($1, $2, now() + sqlc.arg(lifetime)::interval);

-- name: GetSessionUser :one
-- The user of a session that is still good, and how long the session has
-- left in seconds.
SELECT sqlc.embed(u), extract(epoch FROM s.expires_at - now())::float8 AS seconds_left
FROM sessions s
JOIN users u ON u.id = s.user_id
WHERE s.token_hash = $1
  AND s.expires_at > now()
  AND u.disabled_at IS NULL;

-- name: ExtendSession :exec
UPDATE sessions
SET expires_at = now() + sqlc.arg(lifetime)::interval
WHERE token_hash = $1;

-- name: DeleteSession :exec
DELETE FROM sessions
WHERE token_hash = $1;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions
WHERE expires_at < now();

-- name: CountInWindow :one
-- Counts one more of whatever key names in the current window, and returns
-- how many there have been in it.
INSERT INTO rate_limits (key, window_start, count)
VALUES ($1, date_bin(sqlc.arg(period)::interval, now(), timestamptz '2000-01-01'), 1)
ON CONFLICT (key, window_start) DO UPDATE SET count = rate_limits.count + 1
RETURNING count;

-- name: DeleteOldRateLimits :execrows
DELETE FROM rate_limits
WHERE window_start < now() - interval '1 day';
