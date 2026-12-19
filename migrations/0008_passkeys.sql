CREATE TABLE webauthn_credentials (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    credential_id bytea NOT NULL UNIQUE,
    public_key bytea NOT NULL,
    sign_count bigint NOT NULL DEFAULT 0,
    name text NOT NULL DEFAULT 'Passkey',
    aaguid bytea,
    transports text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);

CREATE INDEX webauthn_credentials_actor_idx ON webauthn_credentials (actor_id);

CREATE TABLE webauthn_challenges (
    id uuid PRIMARY KEY,
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    purpose text NOT NULL CHECK (purpose IN ('register', 'login')),
    challenge bytea NOT NULL,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX webauthn_challenges_actor_idx ON webauthn_challenges (actor_id, purpose);
CREATE INDEX webauthn_challenges_expires_idx ON webauthn_challenges (expires_at);
