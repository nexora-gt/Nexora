-- Phase 3 private federation: remote grant state, private cache metadata, and capability indexes.

CREATE TABLE remote_repository_grants (
    origin text NOT NULL,
    repository_uri text NOT NULL,
    actor_uri text NOT NULL,
    role text NOT NULL CHECK (role IN ('read', 'write')),
    expires_at timestamptz,
    received_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    PRIMARY KEY (repository_uri, actor_uri)
);

CREATE INDEX remote_repository_grants_actor_idx
    ON remote_repository_grants (actor_uri)
    WHERE revoked_at IS NULL;

ALTER TABLE inbox_events ADD COLUMN repository_uri text;

CREATE INDEX inbox_events_repository_idx
    ON inbox_events (repository_uri)
    WHERE repository_uri IS NOT NULL;

CREATE INDEX inbox_events_private_expiry_idx
    ON inbox_events (expires_at)
    WHERE visibility = 'private' AND expires_at IS NOT NULL;

CREATE INDEX federation_capabilities_repo_actor_idx
    ON federation_capabilities (repository_id, actor_uri)
    WHERE revoked_at IS NULL;
