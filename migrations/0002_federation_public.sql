-- Phase 2 public federation: remote key cache and idempotency for federated activities.

CREATE TABLE remote_instance_keys (
    origin text NOT NULL,
    key_id text NOT NULL,
    algorithm text NOT NULL DEFAULT 'ed25519',
    public_key bytea NOT NULL,
    fetched_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz,
    revoked_at timestamptz,
    PRIMARY KEY (origin, key_id)
);

CREATE INDEX remote_instance_keys_key_idx ON remote_instance_keys (key_id) WHERE revoked_at IS NULL;

ALTER TABLE issues ADD COLUMN origin_event_id text;

CREATE UNIQUE INDEX issues_origin_event_idx
    ON issues (origin_event_id)
    WHERE origin_event_id IS NOT NULL;

ALTER TABLE issue_comments ADD COLUMN origin_event_id text;

CREATE UNIQUE INDEX issue_comments_origin_event_idx
    ON issue_comments (origin_event_id)
    WHERE origin_event_id IS NOT NULL;

ALTER TABLE pull_requests ADD COLUMN origin_event_id text;

CREATE UNIQUE INDEX pull_requests_origin_event_idx
    ON pull_requests (origin_event_id)
    WHERE origin_event_id IS NOT NULL;

ALTER TABLE pull_request_reviews ADD COLUMN origin_event_id text;

CREATE UNIQUE INDEX pull_request_reviews_origin_event_idx
    ON pull_request_reviews (origin_event_id)
    WHERE origin_event_id IS NOT NULL;

CREATE INDEX inbox_events_object_idx ON inbox_events (object_uri, received_at DESC);
CREATE INDEX inbox_events_type_idx ON inbox_events (event_type);
CREATE INDEX inbox_events_origin_idx ON inbox_events (origin);
