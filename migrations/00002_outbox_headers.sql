-- +goose Up
ALTER TABLE email_outbox ADD COLUMN headers jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE email_outbox DROP COLUMN headers;
