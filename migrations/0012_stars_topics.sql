CREATE TABLE repository_stars (
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repository_id, actor_id)
);

CREATE INDEX repository_stars_actor_idx ON repository_stars (actor_id, created_at DESC);

CREATE TABLE repository_topics (
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    topic text NOT NULL CHECK (topic ~ '^[a-z0-9][a-z0-9-]{0,34}$'),
    PRIMARY KEY (repository_id, topic)
);

CREATE INDEX repository_topics_topic_idx ON repository_topics (topic);
