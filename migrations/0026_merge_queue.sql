CREATE TABLE merge_queue_entries (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    pull_request_id uuid NOT NULL REFERENCES pull_requests (id) ON DELETE CASCADE,
    target_ref text NOT NULL,
    method text NOT NULL DEFAULT 'merge' CHECK (method IN ('merge', 'squash', 'rebase')),
    status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'merged', 'removed', 'failed')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (pull_request_id)
);
CREATE INDEX merge_queue_repo_idx ON merge_queue_entries (repository_id, target_ref, status, created_at);
