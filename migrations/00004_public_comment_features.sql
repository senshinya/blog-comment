-- +goose Up
CREATE TABLE page_subscriptions (
    user_id    bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    page_id    bigint NOT NULL REFERENCES pages(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, page_id)
);
CREATE INDEX page_subscriptions_page_user_idx
    ON page_subscriptions (page_id, user_id);

ALTER TABLE email_outbox
    ADD COLUMN recipient_user_id bigint REFERENCES users(id),
    ADD COLUMN subscription_page_id bigint REFERENCES pages(id);

ALTER TABLE email_outbox DROP CONSTRAINT email_outbox_kind_check;
ALTER TABLE email_outbox ADD CONSTRAINT email_outbox_kind_check
    CHECK (kind IN ('owner_new_comment', 'reply', 'page_subscription'));

UPDATE email_outbox e
SET recipient_user_id = parent.user_id
FROM comments child
JOIN comments parent ON parent.id = child.parent_id
WHERE e.kind = 'reply'
  AND e.comment_id = child.id;

CREATE INDEX email_outbox_recipient_unsent_idx
    ON email_outbox (recipient_user_id, subscription_page_id, id)
    WHERE status IN ('pending', 'dead');

CREATE INDEX comments_recent_live_idx
    ON comments (created_at DESC, id DESC)
    WHERE deleted_at IS NULL;

-- +goose Down
DELETE FROM email_outbox WHERE kind = 'page_subscription';

DROP INDEX comments_recent_live_idx;
DROP INDEX email_outbox_recipient_unsent_idx;

ALTER TABLE email_outbox DROP CONSTRAINT email_outbox_kind_check;
ALTER TABLE email_outbox ADD CONSTRAINT email_outbox_kind_check
    CHECK (kind IN ('owner_new_comment', 'reply'));

ALTER TABLE email_outbox
    DROP COLUMN subscription_page_id,
    DROP COLUMN recipient_user_id;

DROP INDEX page_subscriptions_page_user_idx;
DROP TABLE page_subscriptions;
