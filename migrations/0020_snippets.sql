CREATE TABLE snippets (
    id uuid PRIMARY KEY,
    author_actor_uri text NOT NULL,
    author_actor_id uuid REFERENCES actors (id) ON DELETE SET NULL,
    title text NOT NULL,
    filename text NOT NULL DEFAULT '',
    content text NOT NULL,
    visibility text NOT NULL DEFAULT 'public' CHECK (visibility IN ('public', 'private')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX snippets_author_idx ON snippets (author_actor_id, created_at DESC);
