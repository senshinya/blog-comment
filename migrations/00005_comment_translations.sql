-- +goose Up
CREATE TABLE translation_settings (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    enabled boolean NOT NULL DEFAULT false,
    base_url text NOT NULL DEFAULT '',
    model text NOT NULL DEFAULT '',
    encrypted_api_key bytea NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE comment_translations (
    comment_id bigint PRIMARY KEY REFERENCES comments(id) ON DELETE CASCADE,
    source_md text NOT NULL,
    source_html text NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','ready','failed')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 3),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz,
    lease_token text NOT NULL DEFAULT '',
    source_language text NOT NULL DEFAULT 'und' CHECK (source_language IN ('zh','en','jp','und')),
    bodies jsonb NOT NULL DEFAULT '{}',
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX comment_translations_pending_idx ON comment_translations(next_attempt_at,comment_id)
    WHERE status IN ('pending','running','failed');

-- +goose Down
DROP TABLE comment_translations;
DROP TABLE translation_settings;
