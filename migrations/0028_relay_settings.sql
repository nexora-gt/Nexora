CREATE TABLE instance_relay_settings (
    id smallint PRIMARY KEY CHECK (id = 1),
    relay_url text NOT NULL DEFAULT '',
    token_ciphertext bytea,
    updated_by_actor_uri text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);
