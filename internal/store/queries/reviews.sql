-- name: CreateReview :one
INSERT INTO reviews (owner_id, source_url)
VALUES ($1, $2)
RETURNING *;

-- name: GetReview :one
SELECT * FROM reviews
WHERE id = $1;

-- name: GetReviewForUpdate :one
-- Locks the review, so two requests cannot change its snapshot at once.
SELECT * FROM reviews
WHERE id = $1
FOR UPDATE;

-- name: SetReviewCurrentSnapshot :exec
UPDATE reviews
SET current_snapshot_id = $2
WHERE id = $1;

-- name: SetReviewTitle :exec
UPDATE reviews
SET title = $2
WHERE id = $1;

-- name: CreateSnapshot :one
INSERT INTO snapshots (review_id, version)
VALUES (
    $1,
    (SELECT coalesce(max(version), 0) + 1 FROM snapshots WHERE review_id = $1)
)
RETURNING *;

-- name: GetSnapshot :one
SELECT * FROM snapshots
WHERE id = $1;

-- name: MarkSnapshotCapturing :execrows
UPDATE snapshots
SET status = 'capturing'
WHERE id = $1 AND status = 'pending';

-- name: MarkSnapshotReady :execrows
UPDATE snapshots
SET status = 'ready',
    final_url = $2,
    content_hash = $3,
    storage_key = $4,
    byte_size = $5,
    captured_at = $6
WHERE id = $1 AND status = 'capturing';

-- name: MarkSnapshotFailed :execrows
UPDATE snapshots
SET status = 'failed', error = $2
WHERE id = $1 AND status IN ('pending', 'capturing');

-- name: AcceptSnapshot :execrows
UPDATE snapshots
SET accepted_at = now()
WHERE id = $1 AND status = 'ready' AND accepted_at IS NULL;

-- name: AcceptanceStats :one
-- The first success metric: of the reviews whose capture finished one way or
-- the other, how many had their first snapshot accepted, with no retry.
SELECT
    count(*) FILTER (WHERE first.status IN ('ready', 'failed'))::bigint AS reviews_captured,
    count(*) FILTER (WHERE accepted.id IS NOT NULL)::bigint AS reviews_accepted,
    count(*) FILTER (WHERE first.accepted_at IS NOT NULL)::bigint AS accepted_without_retry
FROM reviews r
JOIN snapshots first ON first.review_id = r.id AND first.version = 1
LEFT JOIN snapshots accepted ON accepted.review_id = r.id AND accepted.accepted_at IS NOT NULL;

-- name: UpsertAsset :exec
INSERT INTO assets (hash, content_type, byte_size, storage_key)
VALUES ($1, $2, $3, $4)
ON CONFLICT (hash) DO NOTHING;

-- name: AssetExists :one
SELECT EXISTS (SELECT 1 FROM assets WHERE hash = $1);

-- name: LinkSnapshotAsset :exec
INSERT INTO snapshot_assets (snapshot_id, asset_hash)
VALUES ($1, $2)
ON CONFLICT DO NOTHING;

-- name: GetSnapshotAsset :one
-- An asset, but only if it belongs to the given snapshot.
SELECT a.*
FROM assets a
JOIN snapshot_assets sa ON sa.asset_hash = a.hash
WHERE sa.snapshot_id = $1 AND a.hash = $2;

-- name: AddMember :exec
-- Makes a user a member of a review. Someone who was removed is a member
-- again.
INSERT INTO members (review_id, user_id, role, joined_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (review_id, user_id) DO UPDATE SET removed_at = NULL;

-- name: IsMember :one
SELECT EXISTS (
    SELECT 1 FROM members
    WHERE review_id = $1 AND user_id = $2 AND removed_at IS NULL
);

-- name: ListReviewsForUser :many
-- The reviews a user may open, newest first.
SELECT r.id, r.title, r.source_url, r.created_at, m.role
FROM members m
JOIN reviews r ON r.id = m.review_id
WHERE m.user_id = $1 AND m.removed_at IS NULL AND r.current_snapshot_id IS NOT NULL
ORDER BY r.created_at DESC
LIMIT 100;
