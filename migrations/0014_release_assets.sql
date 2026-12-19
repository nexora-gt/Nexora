CREATE TABLE release_assets (
    id uuid PRIMARY KEY,
    release_id uuid NOT NULL REFERENCES releases (id) ON DELETE CASCADE,
    name text NOT NULL,
    content_type text NOT NULL DEFAULT 'application/octet-stream',
    size bigint NOT NULL CHECK (size >= 0),
    download_count integer NOT NULL DEFAULT 0,
    uploaded_by_actor_uri text NOT NULL,
    storage_path text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (release_id, name)
);

CREATE INDEX release_assets_release_idx ON release_assets (release_id);
