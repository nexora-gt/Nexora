CREATE TABLE pull_request_comments (
    id uuid PRIMARY KEY,
    pull_request_id uuid NOT NULL REFERENCES pull_requests (id) ON DELETE CASCADE,
    author_actor_uri text NOT NULL,
    author_actor_id uuid REFERENCES actors (id),
    body text NOT NULL,
    file_path text NOT NULL DEFAULT '',
    line integer,
    side text NOT NULL DEFAULT 'new' CHECK (side IN ('new', 'old')),
    commit_sha text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX pull_request_comments_pr_idx ON pull_request_comments (pull_request_id, created_at);
