-- SSH keys, repository subscriptions, branch protections, and shared rate-limit buckets.

CREATE TABLE ssh_keys (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    name text NOT NULL,
    public_key text NOT NULL,
    fingerprint text NOT NULL UNIQUE,
    key_type text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at timestamptz
);

CREATE INDEX ssh_keys_actor_idx ON ssh_keys (actor_id) WHERE revoked_at IS NULL;

CREATE TABLE repository_subscriptions (
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repository_id, actor_uri)
);

CREATE INDEX repository_subscriptions_actor_idx ON repository_subscriptions (actor_uri);

CREATE TABLE branch_protections (
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    pattern text NOT NULL,
    required_approvals integer NOT NULL DEFAULT 0 CHECK (required_approvals >= 0 AND required_approvals <= 20),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repository_id, pattern)
);

CREATE TABLE rate_limit_buckets (
    bucket_key text NOT NULL,
    window_start timestamptz NOT NULL,
    count integer NOT NULL,
    PRIMARY KEY (bucket_key, window_start)
);

CREATE INDEX rate_limit_buckets_window_idx ON rate_limit_buckets (window_start);
