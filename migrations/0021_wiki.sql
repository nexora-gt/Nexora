CREATE TABLE wiki_pages (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    slug text NOT NULL,
    title text NOT NULL,
    body text NOT NULL DEFAULT '',
    author_actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repository_id, slug)
);
CREATE INDEX wiki_pages_repo_idx ON wiki_pages (repository_id, slug);
