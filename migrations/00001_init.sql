-- +goose Up
CREATE TABLE users (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    github_id      bigint NOT NULL UNIQUE,
    login          text NOT NULL,
    name           text NOT NULL DEFAULT '',
    avatar_url     text NOT NULL,
    email          text,
    email_source   text CHECK (email_source IN ('oauth', 'public_profile', 'commit')),
    notify_replies boolean NOT NULL DEFAULT true,
    banned_at      timestamptz,
    ban_reason     text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    user_id    bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);

CREATE TABLE pages (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    key        text NOT NULL UNIQUE,
    title      text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE comments (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    page_id        bigint NOT NULL REFERENCES pages(id),
    parent_id      bigint REFERENCES comments(id),
    user_id        bigint NOT NULL REFERENCES users(id),
    depth          int NOT NULL CHECK (depth >= 0 AND depth <= 50),
    body_md        text NOT NULL,
    body_html      text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    edited_at      timestamptz,
    deleted_at     timestamptz,
    github_node_id text UNIQUE
);
CREATE INDEX comments_page_created_idx ON comments (page_id, created_at, id);
CREATE INDEX comments_parent_idx ON comments (parent_id);
CREATE INDEX comments_user_created_idx ON comments (user_id, created_at);

CREATE TABLE reactions (
    user_id     bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    target_type text NOT NULL CHECK (target_type IN ('page', 'comment')),
    target_id   bigint NOT NULL,
    emoji       text NOT NULL CHECK (emoji IN ('+1', '-1', 'laugh', 'hooray', 'confused', 'heart', 'rocket', 'eyes')),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, target_type, target_id, emoji)
);
CREATE INDEX reactions_target_idx ON reactions (target_type, target_id);

CREATE TABLE email_outbox (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    to_email        text NOT NULL,
    subject         text NOT NULL,
    body_text       text NOT NULL,
    body_html       text NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('owner_new_comment', 'reply')),
    comment_id      bigint REFERENCES comments(id),
    status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'dead', 'cancelled')),
    attempts        int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    sent_at         timestamptz,
    UNIQUE (comment_id, kind, to_email)
);
CREATE INDEX email_outbox_pending_idx ON email_outbox (next_attempt_at) WHERE status = 'pending';

-- +goose Down
DROP TABLE email_outbox;
DROP TABLE reactions;
DROP TABLE comments;
DROP TABLE pages;
DROP TABLE sessions;
DROP TABLE users;
