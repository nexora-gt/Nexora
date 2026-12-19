CREATE TABLE lfs_locks (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    path text NOT NULL,
    owner_actor_uri text NOT NULL,
    owner_actor_id uuid REFERENCES actors (id),
    owner_name text NOT NULL,
    locked_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repository_id, path)
);

CREATE INDEX lfs_locks_repository_idx ON lfs_locks (repository_id, locked_at, id);
