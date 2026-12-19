CREATE TABLE notifications (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    type text NOT NULL,
    actor_uri text NOT NULL,
    repository_id uuid REFERENCES repositories (id) ON DELETE CASCADE,
    subject_type text NOT NULL CHECK (subject_type IN ('issue', 'pull_request', 'repository', 'release')),
    subject_id uuid,
    subject_uri text NOT NULL DEFAULT '',
    title text NOT NULL,
    body text NOT NULL DEFAULT '',
    read_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX notifications_actor_created_idx ON notifications (actor_id, created_at DESC);
CREATE INDEX notifications_actor_unread_idx ON notifications (actor_id) WHERE read_at IS NULL;
CREATE INDEX notifications_actor_uri_idx ON notifications (actor_uri);
