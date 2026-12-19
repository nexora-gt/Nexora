-- Nexora initial schema.
-- Stores actor identity, repository permissions, forge objects, and NP/1 queues.

CREATE TABLE actors (
    id uuid PRIMARY KEY,
    uri text NOT NULL UNIQUE,
    kind text NOT NULL CHECK (kind IN ('local', 'remote')),
    username text NOT NULL,
    instance_domain text NOT NULL,
    display_name text NOT NULL DEFAULT '',
    bio text NOT NULL DEFAULT '',
    avatar_url text NOT NULL DEFAULT '',
    is_admin boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    UNIQUE (instance_domain, username)
);

CREATE INDEX actors_kind_idx ON actors (kind);
CREATE INDEX actors_remote_domain_idx ON actors (instance_domain) WHERE kind = 'remote';

CREATE TABLE users (
    actor_id uuid PRIMARY KEY REFERENCES actors (id) ON DELETE CASCADE,
    password_hash text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE actor_keys (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    key_id text NOT NULL UNIQUE,
    algorithm text NOT NULL DEFAULT 'ed25519',
    public_key bytea NOT NULL,
    private_key_ciphertext bytea,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

CREATE INDEX actor_keys_actor_idx ON actor_keys (actor_id);

CREATE TABLE instances (
    domain text PRIMARY KEY,
    origin text NOT NULL UNIQUE,
    name text NOT NULL DEFAULT '',
    software text NOT NULL DEFAULT '',
    software_version text NOT NULL DEFAULT '',
    protocol_version text NOT NULL DEFAULT 'np/1',
    first_seen_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb
);

CREATE TABLE instance_keys (
    id uuid PRIMARY KEY,
    key_id text NOT NULL UNIQUE,
    algorithm text NOT NULL DEFAULT 'ed25519',
    public_key bytea NOT NULL,
    private_key_ciphertext bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

CREATE TABLE instance_blocks (
    id uuid PRIMARY KEY,
    domain text NOT NULL UNIQUE,
    reason text NOT NULL DEFAULT '',
    blocked_by_actor_id uuid REFERENCES actors (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz
);

CREATE TABLE sessions (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    csrf_token text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    user_agent text NOT NULL DEFAULT '',
    ip_address text NOT NULL DEFAULT ''
);

CREATE INDEX sessions_actor_idx ON sessions (actor_id);
CREATE INDEX sessions_expires_idx ON sessions (expires_at);

CREATE TABLE api_tokens (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    name text NOT NULL,
    token_prefix text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    scopes text[] NOT NULL DEFAULT ARRAY['api', 'git']::text[],
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    expires_at timestamptz,
    revoked_at timestamptz
);

CREATE INDEX api_tokens_actor_idx ON api_tokens (actor_id);

CREATE TABLE repositories (
    id uuid PRIMARY KEY,
    uri text NOT NULL UNIQUE,
    owner_actor_id uuid NOT NULL REFERENCES actors (id),
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    visibility text NOT NULL CHECK (visibility IN ('public', 'private')),
    default_branch text NOT NULL DEFAULT 'main',
    forked_from_uri text,
    accept_remote_contributions boolean NOT NULL DEFAULT true,
    issue_counter integer NOT NULL DEFAULT 0,
    pull_request_counter integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    UNIQUE (owner_actor_id, name)
);

CREATE INDEX repositories_public_idx ON repositories (visibility) WHERE deleted_at IS NULL;
CREATE INDEX repositories_owner_idx ON repositories (owner_actor_id);

CREATE TABLE repository_members (
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('read', 'write', 'admin')),
    created_by_actor_id uuid REFERENCES actors (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (repository_id, actor_id)
);

CREATE TABLE repository_grants (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    actor_uri text NOT NULL,
    role text NOT NULL CHECK (role IN ('read', 'write')),
    granted_by_actor_id uuid NOT NULL REFERENCES actors (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz,
    revoked_at timestamptz,
    revoked_by_actor_id uuid REFERENCES actors (id),
    revoke_reason text NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX repository_grants_active_idx
    ON repository_grants (repository_id, actor_uri)
    WHERE revoked_at IS NULL;

CREATE TABLE protected_refs (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    pattern text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repository_id, pattern)
);

CREATE TABLE labels (
    id uuid PRIMARY KEY,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    name text NOT NULL,
    color text NOT NULL DEFAULT '6366f1',
    description text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repository_id, name)
);

CREATE TABLE issues (
    id uuid PRIMARY KEY,
    uri text NOT NULL UNIQUE,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    number integer NOT NULL,
    author_actor_uri text NOT NULL,
    author_actor_id uuid REFERENCES actors (id),
    title text NOT NULL CHECK (length(title) > 0),
    body text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('open', 'closed')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    closed_at timestamptz,
    deleted_at timestamptz,
    UNIQUE (repository_id, number)
);

CREATE INDEX issues_repository_state_idx ON issues (repository_id, state) WHERE deleted_at IS NULL;

CREATE TABLE issue_comments (
    id uuid PRIMARY KEY,
    uri text NOT NULL UNIQUE,
    issue_id uuid NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    author_actor_uri text NOT NULL,
    author_actor_id uuid REFERENCES actors (id),
    body text NOT NULL CHECK (length(body) > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz
);

CREATE INDEX issue_comments_issue_idx ON issue_comments (issue_id, created_at);

CREATE TABLE issue_labels (
    issue_id uuid NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    label_id uuid NOT NULL REFERENCES labels (id) ON DELETE CASCADE,
    PRIMARY KEY (issue_id, label_id)
);

CREATE TABLE issue_assignees (
    issue_id uuid NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    actor_uri text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (issue_id, actor_uri)
);

CREATE TABLE pull_requests (
    id uuid PRIMARY KEY,
    uri text NOT NULL UNIQUE,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    number integer NOT NULL,
    author_actor_uri text NOT NULL,
    author_actor_id uuid REFERENCES actors (id),
    title text NOT NULL CHECK (length(title) > 0),
    body text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('open', 'closed', 'merged')),
    source_repository_uri text NOT NULL,
    source_repository_id uuid REFERENCES repositories (id),
    source_ref text NOT NULL,
    target_ref text NOT NULL,
    base_sha text NOT NULL,
    head_sha text NOT NULL,
    merged_sha text,
    merged_by_actor_uri text,
    merged_at timestamptz,
    closed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (repository_id, number)
);

CREATE INDEX pull_requests_repository_state_idx ON pull_requests (repository_id, state);

CREATE TABLE pull_request_reviews (
    id uuid PRIMARY KEY,
    uri text NOT NULL UNIQUE,
    pull_request_id uuid NOT NULL REFERENCES pull_requests (id) ON DELETE CASCADE,
    reviewer_actor_uri text NOT NULL,
    reviewer_actor_id uuid REFERENCES actors (id),
    state text NOT NULL CHECK (state IN ('approved', 'changes_requested', 'commented')),
    body text NOT NULL DEFAULT '',
    commit_sha text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX pull_request_reviews_pr_idx ON pull_request_reviews (pull_request_id, created_at);

CREATE TABLE pull_request_commits (
    pull_request_id uuid NOT NULL REFERENCES pull_requests (id) ON DELETE CASCADE,
    sha text NOT NULL,
    position integer NOT NULL,
    message text NOT NULL DEFAULT '',
    author_name text NOT NULL DEFAULT '',
    author_email text NOT NULL DEFAULT '',
    authored_at timestamptz,
    PRIMARY KEY (pull_request_id, sha),
    UNIQUE (pull_request_id, position)
);

CREATE TABLE outbox_events (
    id uuid PRIMARY KEY,
    event_id text NOT NULL UNIQUE,
    event_type text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('activity', 'event')),
    actor_uri text NOT NULL,
    origin text NOT NULL,
    object_uri text NOT NULL,
    visibility text NOT NULL CHECK (visibility IN ('public', 'private')),
    payload jsonb NOT NULL,
    raw_body bytea NOT NULL,
    actor_signature text NOT NULL DEFAULT '',
    causation_id text,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX outbox_events_created_idx ON outbox_events (created_at);

CREATE TABLE deliveries (
    id uuid PRIMARY KEY,
    event_id uuid NOT NULL REFERENCES outbox_events (id) ON DELETE CASCADE,
    target_origin text NOT NULL,
    status text NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'delivering', 'delivered', 'failed', 'dead')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_status_code integer,
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    delivered_at timestamptz,
    UNIQUE (event_id, target_origin)
);

CREATE INDEX deliveries_due_idx ON deliveries (status, next_attempt_at);

CREATE TABLE inbox_events (
    id uuid PRIMARY KEY,
    event_id text NOT NULL UNIQUE,
    kind text NOT NULL,
    event_type text NOT NULL,
    actor_uri text NOT NULL,
    origin text NOT NULL,
    object_uri text NOT NULL,
    visibility text NOT NULL,
    raw_body bytea NOT NULL,
    actor_signature text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'received'
        CHECK (status IN ('received', 'processed', 'rejected')),
    error text NOT NULL DEFAULT '',
    received_at timestamptz NOT NULL DEFAULT now(),
    processed_at timestamptz,
    expires_at timestamptz
);

CREATE INDEX inbox_events_expires_idx ON inbox_events (expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE federation_capabilities (
    id uuid PRIMARY KEY,
    token_hash bytea NOT NULL UNIQUE,
    repository_id uuid NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    actor_uri text NOT NULL,
    target_origin text NOT NULL,
    purpose text NOT NULL,
    ref text NOT NULL,
    commit_sha text NOT NULL,
    created_by_actor_id uuid REFERENCES actors (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);

CREATE TABLE replay_nonces (
    origin text NOT NULL,
    nonce text NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (origin, nonce)
);

CREATE INDEX replay_nonces_expires_idx ON replay_nonces (expires_at);

CREATE TABLE audit_logs (
    id uuid PRIMARY KEY,
    actor_uri text NOT NULL DEFAULT '',
    action text NOT NULL,
    target_type text NOT NULL DEFAULT '',
    target_id text NOT NULL DEFAULT '',
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    ip_address text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_logs_created_idx ON audit_logs (created_at);
