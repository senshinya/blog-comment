-- +goose Up
CREATE TABLE admin_jobs (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind                text NOT NULL CHECK (kind IN ('import_giscus', 'rerender')),
    status              text NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled', 'interrupted')),
    params              jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(params::text) <= 16384),
    progress            jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(progress::text) <= 65536),
    result              jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(result::text) <= 65536),
    error_code          text,
    error_summary       text CHECK (char_length(error_summary) <= 2048),
    requested_by        bigint NOT NULL REFERENCES users(id),
    retry_of            bigint REFERENCES admin_jobs(id),
    cancel_requested_at timestamptz,
    started_at          timestamptz,
    finished_at         timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX admin_jobs_one_active_idx
    ON admin_jobs ((true)) WHERE status IN ('queued', 'running');
CREATE INDEX admin_jobs_created_idx ON admin_jobs (created_at DESC, id DESC);

CREATE TABLE admin_audit_logs (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor_user_id bigint NOT NULL REFERENCES users(id),
    action        text NOT NULL,
    resource_type text NOT NULL CHECK (resource_type IN ('comment', 'user', 'outbox', 'job', 'system')),
    resource_id   text,
    outcome       text NOT NULL CHECK (outcome IN ('succeeded', 'rejected', 'failed')),
    metadata      jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (octet_length(metadata::text) <= 8192),
    request_id    text NOT NULL CHECK (char_length(request_id) <= 64),
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX admin_audit_created_idx ON admin_audit_logs (created_at DESC, id DESC);
CREATE INDEX users_lower_email_idx ON users (lower(email)) WHERE email IS NOT NULL;
CREATE INDEX outbox_lower_email_idx ON email_outbox (lower(to_email));

-- +goose Down
DROP INDEX outbox_lower_email_idx;
DROP INDEX users_lower_email_idx;
DROP TABLE admin_audit_logs;
DROP TABLE admin_jobs;
