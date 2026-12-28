-- Wiki revisions, snippet comments/history/fork, and instance settings.

CREATE TABLE wiki_revisions (
    id uuid PRIMARY KEY,
    page_id uuid NOT NULL REFERENCES wiki_pages (id) ON DELETE CASCADE,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    slug text NOT NULL,
    title text NOT NULL,
    body text NOT NULL DEFAULT '',
    author_actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX wiki_revisions_page_idx ON wiki_revisions (page_id, created_at DESC);
CREATE INDEX wiki_revisions_repo_idx ON wiki_revisions (repository_id, created_at DESC);

CREATE TABLE snippet_comments (
    id uuid PRIMARY KEY,
    snippet_id uuid NOT NULL REFERENCES snippets (id) ON DELETE CASCADE,
    author_actor_uri text NOT NULL,
    author_actor_id uuid REFERENCES actors (id) ON DELETE SET NULL,
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX snippet_comments_snippet_idx ON snippet_comments (snippet_id, created_at);

CREATE TABLE snippet_revisions (
    id uuid PRIMARY KEY,
    snippet_id uuid NOT NULL REFERENCES snippets (id) ON DELETE CASCADE,
    title text NOT NULL,
    filename text NOT NULL DEFAULT '',
    content text NOT NULL,
    visibility text NOT NULL,
    author_actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX snippet_revisions_snippet_idx ON snippet_revisions (snippet_id, created_at DESC);

ALTER TABLE snippets ADD COLUMN forked_from_id uuid REFERENCES snippets (id) ON DELETE SET NULL;

CREATE TABLE instance_settings (
    id smallint PRIMARY KEY CHECK (id = 1),
    instance_name text NOT NULL DEFAULT '',
    registration_enabled boolean,
    updated_by_actor_uri text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);
