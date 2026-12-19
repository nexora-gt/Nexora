CREATE TABLE protected_tags (
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    pattern text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repository_id, pattern)
);
