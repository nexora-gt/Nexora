ALTER TABLE branch_protections ADD COLUMN required_checks text[] NOT NULL DEFAULT '{}';

CREATE TABLE commit_statuses (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    sha text NOT NULL,
    context text NOT NULL,
    state text NOT NULL CHECK (state IN ('pending', 'success', 'failure', 'error')),
    description text NOT NULL DEFAULT '',
    target_url text NOT NULL DEFAULT '',
    creator_actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repository_id, sha, context)
);

CREATE INDEX commit_statuses_sha_idx ON commit_statuses (repository_id, sha);
