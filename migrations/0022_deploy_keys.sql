CREATE TABLE deploy_keys (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    name text NOT NULL,
    public_key text NOT NULL,
    fingerprint text NOT NULL UNIQUE,
    read_only boolean NOT NULL DEFAULT true,
    created_by_actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE INDEX deploy_keys_repo_idx ON deploy_keys (repository_id);
