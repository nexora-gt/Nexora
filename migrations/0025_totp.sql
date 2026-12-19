ALTER TABLE users ADD COLUMN totp_secret_ciphertext bytea;
ALTER TABLE users ADD COLUMN totp_enabled boolean NOT NULL DEFAULT false;
CREATE TABLE totp_recovery_codes (
    actor_id uuid NOT NULL REFERENCES actors (id) ON DELETE CASCADE,
    code_hash bytea NOT NULL,
    used_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (actor_id, code_hash)
);
