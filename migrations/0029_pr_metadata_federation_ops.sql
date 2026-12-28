-- PR metadata (labels, assignees, milestone), PR comment federation,
-- review dismissal, release federation idempotency, instance allowlist, and
-- per-user notification preferences.

ALTER TABLE pull_requests ADD COLUMN milestone_id uuid REFERENCES milestones (id) ON DELETE SET NULL;

CREATE INDEX pull_requests_milestone_idx ON pull_requests (milestone_id) WHERE milestone_id IS NOT NULL;

CREATE TABLE pull_request_labels (
    pull_request_id uuid NOT NULL REFERENCES pull_requests (id) ON DELETE CASCADE,
    label_id uuid NOT NULL REFERENCES labels (id) ON DELETE CASCADE,
    PRIMARY KEY (pull_request_id, label_id)
);

CREATE TABLE pull_request_assignees (
    pull_request_id uuid NOT NULL REFERENCES pull_requests (id) ON DELETE CASCADE,
    actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (pull_request_id, actor_uri)
);

ALTER TABLE pull_request_comments ADD COLUMN origin_event_id text;

CREATE UNIQUE INDEX pull_request_comments_origin_event_idx
    ON pull_request_comments (origin_event_id)
    WHERE origin_event_id IS NOT NULL;

ALTER TABLE pull_request_reviews ADD COLUMN dismissed_at timestamptz;

ALTER TABLE releases ADD COLUMN origin_event_id text;

CREATE UNIQUE INDEX releases_origin_event_idx
    ON releases (origin_event_id)
    WHERE origin_event_id IS NOT NULL;

CREATE TABLE instance_allowlist (
    domain text PRIMARY KEY,
    reason text NOT NULL DEFAULT '',
    created_by_actor_id uuid REFERENCES actors (id),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE notification_preferences (
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    category text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (actor_id, category)
);
