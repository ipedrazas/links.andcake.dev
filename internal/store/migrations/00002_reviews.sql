-- +goose Up
CREATE TABLE reviews (
    id                  uuid PRIMARY KEY DEFAULT uuidv7(),
    owner_id            uuid NOT NULL REFERENCES users (id),
    title               text NOT NULL DEFAULT '',
    source_url          text NOT NULL,
    current_snapshot_id uuid,
    disabled_at         timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX reviews_owner_id_idx ON reviews (owner_id);

-- A snapshot row is written once per capture attempt. Once its status is
-- 'ready' it never changes; a retry or a new version is a new row.
CREATE TABLE snapshots (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    review_id    uuid NOT NULL REFERENCES reviews (id) ON DELETE CASCADE,
    version      integer NOT NULL,
    status       text NOT NULL DEFAULT 'pending'
                 CHECK (status IN ('pending', 'capturing', 'ready', 'failed')),
    mode         text NOT NULL DEFAULT 'full' CHECK (mode IN ('full', 'reader')),
    error        text,          -- shown to the owner when status is 'failed'
    final_url    text,          -- where the page ended up after redirects
    content_hash text,          -- sha256 of the stored HTML document
    storage_key  text,          -- object storage key of the HTML document
    byte_size    bigint,        -- HTML plus all assets
    captured_at  timestamptz,
    accepted_at  timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (review_id, version)
);

ALTER TABLE reviews
    ADD CONSTRAINT reviews_current_snapshot_fk
    FOREIGN KEY (current_snapshot_id) REFERENCES snapshots (id) ON DELETE SET NULL;

-- Assets are stored once per distinct content and shared between snapshots.
CREATE TABLE assets (
    hash         text PRIMARY KEY,   -- sha256 of the content, hex
    content_type text NOT NULL,
    byte_size    bigint NOT NULL,
    storage_key  text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE snapshot_assets (
    snapshot_id uuid NOT NULL REFERENCES snapshots (id) ON DELETE CASCADE,
    asset_hash  text NOT NULL REFERENCES assets (hash),
    PRIMARY KEY (snapshot_id, asset_hash)
);

CREATE INDEX snapshot_assets_asset_hash_idx ON snapshot_assets (asset_hash);

-- +goose Down
ALTER TABLE reviews DROP CONSTRAINT reviews_current_snapshot_fk;
DROP TABLE snapshot_assets;
DROP TABLE assets;
DROP TABLE snapshots;
DROP TABLE reviews;
