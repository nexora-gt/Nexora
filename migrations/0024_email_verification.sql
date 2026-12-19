ALTER TABLE users ADD COLUMN email_verified_at timestamptz;
CREATE TABLE email_verification_tokens (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    email text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX email_verification_tokens_actor_idx ON email_verification_tokens (actor_id);
