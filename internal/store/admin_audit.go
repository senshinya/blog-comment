package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// AdminAudit 是一条不可变的管理操作审计记录。
type AdminAudit struct {
	ID, ActorUserID                          int64
	Action, ResourceType, Outcome, RequestID string
	ResourceID                               *string
	Metadata                                 map[string]any
	CreatedAt                                time.Time
}

// AdminAuditQuery 定义审计记录的游标与可选筛选条件。
type AdminAuditQuery struct {
	BeforeID                      int64
	Limit                         int
	Action, ResourceType, Outcome string
}

var adminAuditColumns = []string{
	"id", "actor_user_id", "action", "resource_type", "resource_id", "outcome", "metadata", "request_id", "created_at",
}

func adminAuditCols(alias string) string { return prefixCols(alias, adminAuditColumns) }

func (a *AdminAudit) scanDests() []any {
	return []any{&a.ID, &a.ActorUserID, &a.Action, &a.ResourceType, &a.ResourceID, &a.Outcome, &a.Metadata, &a.RequestID, &a.CreatedAt}
}

// InsertAdminAudit 追加一条管理操作审计记录。
func (s *Store) InsertAdminAudit(ctx context.Context, audit AdminAudit) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO admin_audit_logs (actor_user_id, action, resource_type, resource_id, outcome, metadata, request_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		audit.ActorUserID, audit.Action, audit.ResourceType, audit.ResourceID, audit.Outcome, nonNilJSON(audit.Metadata), audit.RequestID)
	return err
}

// QueryAdminAudit 按 created_at、ID 倒序查询审计记录，支持游标及可选筛选。
func (s *Store) QueryAdminAudit(ctx context.Context, q AdminAuditQuery) ([]AdminAudit, error) {
	rows, err := s.db.Query(ctx, `
		WITH boundary AS (
			SELECT created_at, id FROM admin_audit_logs WHERE id = $1
		)
		SELECT `+adminAuditCols("a")+`
		FROM admin_audit_logs a
		WHERE ($1 = 0 OR EXISTS (
			SELECT 1 FROM boundary b WHERE (a.created_at, a.id) < (b.created_at, b.id)
		))
			AND ($3 = '' OR a.action = $3)
			AND ($4 = '' OR a.resource_type = $4)
			AND ($5 = '' OR a.outcome = $5)
		ORDER BY a.created_at DESC, a.id DESC
		LIMIT $2`, q.BeforeID, q.Limit, q.Action, q.ResourceType, q.Outcome)
	if err != nil {
		return nil, err
	}
	return scanAdminAudit(rows)
}

func scanAdminAudit(rows pgx.Rows) ([]AdminAudit, error) {
	defer rows.Close()
	var audits []AdminAudit
	for rows.Next() {
		var audit AdminAudit
		if err := rows.Scan(audit.scanDests()...); err != nil {
			return nil, err
		}
		audits = append(audits, audit)
	}
	return audits, rows.Err()
}
