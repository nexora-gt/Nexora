-- Organizations as local owners, plus email and password reset support.

ALTER TABLE actors DROP CONSTRAINT IF EXISTS actors_kind_check;
ALTER TABLE actors ADD CONSTRAINT actors_kind_check CHECK (kind IN ('local', 'remote', 'organization'));

CREATE TABLE organization_members (
    org_actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('owner', 'admin', 'member')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_actor_id, actor_id)
);

CREATE INDEX organization_members_actor_idx ON organization_members (actor_id);

ALTER TABLE users ADD COLUMN email text;

CREATE UNIQUE INDEX users_email_unique_idx ON users (lower(email)) WHERE email IS NOT NULL;

CREATE TABLE password_reset_tokens (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    used_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX password_reset_tokens_actor_idx ON password_reset_tokens (actor_id);
