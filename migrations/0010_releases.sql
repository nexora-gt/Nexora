CREATE TABLE releases (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    tag_name text NOT NULL,
    name text NOT NULL DEFAULT '',
    body text NOT NULL DEFAULT '',
    author_actor_uri text NOT NULL,
    author_actor_id uuid REFERENCES actors (id),
    draft boolean NOT NULL DEFAULT false,
    prerelease boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz,
    UNIQUE (repository_id, tag_name)
);

CREATE INDEX releases_repo_created_idx ON releases (repository_id, created_at DESC);
