package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type TranslationSettings struct {
	Enabled         bool
	BaseURL, Model  string
	EncryptedAPIKey []byte
}

func (s *Store) GetTranslationSettings(ctx context.Context) (TranslationSettings, error) {
	var c TranslationSettings
	err := s.db.QueryRow(ctx, `SELECT enabled,base_url,model,encrypted_api_key FROM translation_settings WHERE id=true`).Scan(&c.Enabled, &c.BaseURL, &c.Model, &c.EncryptedAPIKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil
	}
	return c, err
}

// TranslationSettingsForShare binds worker claims to the configuration saved at claim time.
// Call inside the same short transaction as ClaimCommentTranslation.
func (s *Store) TranslationSettingsForShare(ctx context.Context) (TranslationSettings, error) {
	var c TranslationSettings
	err := s.db.QueryRow(ctx, `SELECT enabled,base_url,model,encrypted_api_key FROM translation_settings WHERE id=true FOR SHARE`).Scan(&c.Enabled, &c.BaseURL, &c.Model, &c.EncryptedAPIKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil
	}
	return c, err
}

// LockTranslationSettings serializes updates, including concurrent first-time configuration.
// It must be called inside a transaction.
func (s *Store) LockTranslationSettings(ctx context.Context) (TranslationSettings, error) {
	if _, err := s.db.Exec(ctx, `INSERT INTO translation_settings(id) VALUES(true) ON CONFLICT(id) DO NOTHING`); err != nil {
		return TranslationSettings{}, err
	}
	var c TranslationSettings
	err := s.db.QueryRow(ctx, `SELECT enabled,base_url,model,encrypted_api_key FROM translation_settings WHERE id=true FOR UPDATE`).Scan(&c.Enabled, &c.BaseURL, &c.Model, &c.EncryptedAPIKey)
	return c, err
}

// RestartCommentTranslations fences old in-flight calls and retries failures after an owner saves configuration.
func (s *Store) RestartCommentTranslations(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `UPDATE comment_translations SET status='pending',attempts=0,next_attempt_at=now(),lease_until=NULL,lease_token='',updated_at=now()
 WHERE status IN ('running','failed')`)
	return err
}

func (s *Store) SaveTranslationSettings(ctx context.Context, c TranslationSettings) error {
	_, err := s.db.Exec(ctx, `INSERT INTO translation_settings(id,enabled,base_url,model,encrypted_api_key)
 VALUES(true,$1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET enabled=excluded.enabled,base_url=excluded.base_url,
 model=excluded.model,encrypted_api_key=excluded.encrypted_api_key,updated_at=now()`, c.Enabled, c.BaseURL, c.Model, c.EncryptedAPIKey)
	return err
}

type CommentTranslation struct {
	CommentID                    int64
	SourceMD, SourceHTML, Status string
	Attempts                     int
	LeaseToken, SourceLanguage   string
	Bodies                       map[string]string
}

// QueueCommentTranslations deduplicates reads and resets only when original content changes.
func (s *Store) QueueCommentTranslations(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := s.db.Exec(ctx, `INSERT INTO comment_translations(comment_id,source_md,source_html)
 SELECT id,body_md,body_html FROM comments WHERE id=ANY($1) AND deleted_at IS NULL ORDER BY id
 ON CONFLICT(comment_id) DO UPDATE SET source_md=excluded.source_md,source_html=excluded.source_html,
 status='pending',attempts=0,next_attempt_at=now(),lease_until=NULL,lease_token='',source_language='und',bodies='{}',updated_at=now()
 WHERE comment_translations.source_md IS DISTINCT FROM excluded.source_md OR comment_translations.source_html IS DISTINCT FROM excluded.source_html`, ids)
	return err
}

func (s *Store) GetCommentTranslations(ctx context.Context, ids []int64) ([]CommentTranslation, error) {
	rows, err := s.db.Query(ctx, `SELECT t.comment_id,t.source_md,t.source_html,t.status,t.attempts,t.lease_token,t.source_language,t.bodies
 FROM comment_translations t JOIN comments c ON c.id=t.comment_id
 WHERE c.id=ANY($1) AND c.deleted_at IS NULL AND c.body_md=t.source_md AND c.body_html=t.source_html`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []CommentTranslation{}
	for rows.Next() {
		var r CommentTranslation
		if err := rows.Scan(&r.CommentID, &r.SourceMD, &r.SourceHTML, &r.Status, &r.Attempts, &r.LeaseToken, &r.SourceLanguage, &r.Bodies); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (s *Store) ClaimCommentTranslation(ctx context.Context, now, until time.Time, token string) (*CommentTranslation, error) {
	// A process may die during its final attempt; expose a terminal failure after that lease expires.
	if _, err := s.db.Exec(ctx, `UPDATE comment_translations SET status='failed',lease_token='',lease_until=NULL
 WHERE status='running' AND attempts=3 AND lease_until <= $1`, now); err != nil {
		return nil, err
	}
	var r CommentTranslation
	err := s.db.QueryRow(ctx, `WITH candidate AS (
 SELECT t.comment_id FROM comment_translations t JOIN comments c ON c.id=t.comment_id
 WHERE c.deleted_at IS NULL AND c.body_md=t.source_md AND c.body_html=t.source_html AND t.attempts<3
 AND ((t.status IN ('pending','failed') AND t.next_attempt_at <= $1) OR (t.status='running' AND t.lease_until <= $1))
 ORDER BY t.next_attempt_at,t.comment_id FOR UPDATE OF t SKIP LOCKED LIMIT 1)
 UPDATE comment_translations t SET status='running',attempts=attempts+1,lease_until=$2,lease_token=$3,updated_at=now()
 FROM candidate WHERE t.comment_id=candidate.comment_id
 RETURNING t.comment_id,t.source_md,t.source_html,t.status,t.attempts,t.lease_token,t.source_language,t.bodies`, now, until, token).
		Scan(&r.CommentID, &r.SourceMD, &r.SourceHTML, &r.Status, &r.Attempts, &r.LeaseToken, &r.SourceLanguage, &r.Bodies)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) FinishCommentTranslation(ctx context.Context, r CommentTranslation, sourceLanguage string, bodies map[string]string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE comment_translations t SET status='ready',source_language=$4,bodies=$5,lease_until=NULL,lease_token='',updated_at=now()
 FROM comments c WHERE t.comment_id=$1 AND t.lease_token=$2 AND t.status='running' AND t.source_md=$3
 AND c.id=t.comment_id AND c.deleted_at IS NULL AND c.body_md=t.source_md AND c.body_html=t.source_html`, r.CommentID, r.LeaseToken, r.SourceMD, sourceLanguage, bodies)
	return tag.RowsAffected() == 1, err
}

func (s *Store) FailCommentTranslation(ctx context.Context, r CommentTranslation, next time.Time) error {
	_, err := s.db.Exec(ctx, `UPDATE comment_translations SET status='failed',next_attempt_at=$3,lease_until=NULL,lease_token='',updated_at=now()
 WHERE comment_id=$1 AND lease_token=$2 AND status='running'`, r.CommentID, r.LeaseToken, next)
	return err
}

// RefreshCommentTranslation replaces even ready results and fences any old worker.
func (s *Store) RefreshCommentTranslation(ctx context.Context, id int64) error {
	tag, err := s.db.Exec(ctx, `INSERT INTO comment_translations(comment_id,source_md,source_html)
 SELECT id,body_md,body_html FROM comments WHERE id=$1 AND deleted_at IS NULL
 ON CONFLICT(comment_id) DO UPDATE SET source_md=excluded.source_md,source_html=excluded.source_html,
 status='pending',attempts=0,next_attempt_at=now(),lease_until=NULL,lease_token='',source_language='und',bodies='{}',updated_at=now()`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return s.commentStateError(ctx, id)
	}
	return nil
}

// RefreshAllCommentTranslations queues a snapshot of every live comment and invalidates old leases.
// Call within the owner's audited transaction; translation requests run later in the worker.
func (s *Store) RefreshAllCommentTranslations(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `INSERT INTO comment_translations(comment_id,source_md,source_html)
 SELECT id,body_md,body_html FROM comments WHERE deleted_at IS NULL ORDER BY id
 ON CONFLICT(comment_id) DO UPDATE SET source_md=excluded.source_md,source_html=excluded.source_html,
 status='pending',attempts=0,next_attempt_at=now(),lease_until=NULL,lease_token='',source_language='und',bodies='{}',updated_at=now()`)
	return tag.RowsAffected(), err
}
