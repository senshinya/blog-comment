package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/senshinya/blog-comment/internal/apperr"
)

// AdminJob 是一项后台管理任务。
type AdminJob struct {
	ID                                       int64
	Kind, Status                             string
	Params, Progress, Result                 map[string]any
	ErrorCode, ErrorSummary                  *string
	RequestedBy                              int64
	RetryOf                                  *int64
	CancelRequestedAt, StartedAt, FinishedAt *time.Time
	CreatedAt, UpdatedAt                     time.Time
}

// CreateAdminJobParams 是创建管理任务所需的字段。
type CreateAdminJobParams struct {
	Kind        string
	Params      map[string]any
	RequestedBy int64
	RetryOf     *int64
}

// FinishAdminJobParams 是完成运行中任务时记录的结果。
type FinishAdminJobParams struct {
	Status                  string
	Result                  map[string]any
	ErrorCode, ErrorSummary *string
}

var adminJobColumns = []string{
	"id", "kind", "status", "params", "progress", "result", "error_code", "error_summary",
	"requested_by", "retry_of", "cancel_requested_at", "started_at", "finished_at", "created_at", "updated_at",
}

func adminJobCols(alias string) string { return prefixCols(alias, adminJobColumns) }

func (j *AdminJob) scanDests() []any {
	return []any{
		&j.ID, &j.Kind, &j.Status, &j.Params, &j.Progress, &j.Result, &j.ErrorCode, &j.ErrorSummary,
		&j.RequestedBy, &j.RetryOf, &j.CancelRequestedAt, &j.StartedAt, &j.FinishedAt, &j.CreatedAt, &j.UpdatedAt,
	}
}

func nonNilJSON(value map[string]any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	return value
}

// CreateAdminJob 创建 queued 任务；同时存在 queued 或 running 任务时返回 ErrConflict。
func (s *Store) CreateAdminJob(ctx context.Context, p CreateAdminJobParams) (*AdminJob, error) {
	var job AdminJob
	err := s.db.QueryRow(ctx, `
		INSERT INTO admin_jobs (kind, status, params, requested_by, retry_of)
		VALUES ($1, 'queued', $2, $3, $4)
		RETURNING `+adminJobCols("admin_jobs"),
		p.Kind, nonNilJSON(p.Params), p.RequestedBy, p.RetryOf).Scan(job.scanDests()...)
	if err != nil {
		return nil, mapAdminJobActiveConflict(err)
	}
	return &job, nil
}

func mapAdminJobActiveConflict(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "admin_jobs_one_active_idx" {
		return apperr.ErrConflict
	}
	return err
}

// ClaimAdminJob 原子地领取最早的 queued 任务；无待领取任务时返回 nil。
func (s *Store) ClaimAdminJob(ctx context.Context) (*AdminJob, error) {
	var job AdminJob
	err := s.db.QueryRow(ctx, `
		UPDATE admin_jobs
		SET status = 'running', started_at = now(), updated_at = now()
		WHERE id = (
			SELECT id FROM admin_jobs
			WHERE status = 'queued'
			ORDER BY id
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+adminJobCols("admin_jobs")).Scan(job.scanDests()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// GetAdminJob 返回一项管理任务。
func (s *Store) GetAdminJob(ctx context.Context, id int64) (*AdminJob, error) {
	var job AdminJob
	err := s.db.QueryRow(ctx, `SELECT `+adminJobCols("j")+` FROM admin_jobs j WHERE j.id = $1`, id).Scan(job.scanDests()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// UpdateAdminJobProgress 仅允许更新运行中任务的进度。
func (s *Store) UpdateAdminJobProgress(ctx context.Context, id int64, progress map[string]any) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE admin_jobs SET progress = $2, updated_at = now()
		WHERE id = $1 AND status = 'running'`, id, nonNilJSON(progress))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return s.adminJobStateError(ctx, id)
}

// CancelOrRequestAdminJob 取消 queued 任务，或为 running 任务登记取消请求。
// 返回值为变更前的状态。
func (s *Store) CancelOrRequestAdminJob(ctx context.Context, id int64) (string, error) {
	var newStatus string
	err := s.db.QueryRow(ctx, `
		UPDATE admin_jobs
		SET status = CASE WHEN status = 'queued' THEN 'cancelled' ELSE status END,
			cancel_requested_at = CASE WHEN status = 'running' THEN now() ELSE cancel_requested_at END,
			finished_at = CASE WHEN status = 'queued' THEN now() ELSE finished_at END,
			updated_at = now()
		WHERE id = $1 AND status IN ('queued', 'running')
		RETURNING status`, id).Scan(&newStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", s.adminJobStateError(ctx, id)
	}
	if err != nil {
		return "", err
	}
	switch newStatus {
	case "cancelled":
		return "queued", nil
	case "running":
		return "running", nil
	default:
		return "", apperr.ErrConflict
	}
}

// FinishAdminJob 将 running 任务转为终态。
func (s *Store) FinishAdminJob(ctx context.Context, id int64, p FinishAdminJobParams) error {
	if !adminJobTerminalStatus(p.Status) {
		return apperr.Invalid("status", "必须是 succeeded、failed、cancelled 或 interrupted")
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE admin_jobs
		SET status = $2, result = $3, error_code = $4, error_summary = $5,
			finished_at = now(), updated_at = now()
		WHERE id = $1 AND status = 'running'`,
		id, p.Status, nonNilJSON(p.Result), p.ErrorCode, p.ErrorSummary)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	return s.adminJobStateError(ctx, id)
}

func adminJobTerminalStatus(status string) bool {
	switch status {
	case "succeeded", "failed", "cancelled", "interrupted":
		return true
	default:
		return false
	}
}

func (s *Store) adminJobStateError(ctx context.Context, id int64) error {
	var exists bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM admin_jobs WHERE id = $1)`, id).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return apperr.ErrNotFound
	}
	return apperr.ErrConflict
}

// InterruptRunningAdminJobs 将所有运行中任务标记为 interrupted，供启动恢复使用。
func (s *Store) InterruptRunningAdminJobs(ctx context.Context) (int64, error) {
	tag, err := s.db.Exec(ctx, `
		UPDATE admin_jobs
		SET status = 'interrupted', finished_at = now(), updated_at = now()
		WHERE status = 'running'`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// HasRecentImportDryRun 报告指定用户是否完成过匹配参数的近期成功导入预演。
func (s *Store) HasRecentImportDryRun(ctx context.Context, requestedBy int64, params map[string]any, finishedSince time.Time) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM admin_jobs
			WHERE kind = 'import_giscus' AND status = 'succeeded'
				AND requested_by = $1 AND params = $2
				AND params @> '{"dry_run": true}'::jsonb
				AND finished_at >= $3
		)`, requestedBy, nonNilJSON(params), finishedSince).Scan(&exists)
	return exists, err
}

// ListAdminJobs 按 created_at、ID 倒序列出任务，支持游标和可选 kind、status 筛选。
func (s *Store) ListAdminJobs(ctx context.Context, beforeID int64, limit int, kind, status string) ([]AdminJob, error) {
	rows, err := s.db.Query(ctx, `
		WITH boundary AS (
			SELECT created_at, id FROM admin_jobs WHERE id = $1
		)
		SELECT `+adminJobCols("j")+`
		FROM admin_jobs j
		WHERE ($1 = 0 OR EXISTS (
			SELECT 1 FROM boundary b WHERE (j.created_at, j.id) < (b.created_at, b.id)
		))
			AND ($3 = '' OR j.kind = $3)
			AND ($4 = '' OR j.status = $4)
		ORDER BY j.created_at DESC, j.id DESC
		LIMIT $2`, beforeID, limit, kind, status)
	if err != nil {
		return nil, err
	}
	return scanAdminJobs(rows)
}

func scanAdminJobs(rows pgx.Rows) ([]AdminJob, error) {
	defer rows.Close()
	var jobs []AdminJob
	for rows.Next() {
		var job AdminJob
		if err := rows.Scan(job.scanDests()...); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}
