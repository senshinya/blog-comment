package store

import (
	"context"
	"time"
)

type TargetType string

const (
	TargetPage    TargetType = "page"
	TargetComment TargetType = "comment"
)

// Target 是 reaction 的对象：页面或评论。
type Target struct {
	Type TargetType
	ID   int64
}

func (s *Store) AddReaction(ctx context.Context, userID int64, t Target, emoji string) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO reactions (user_id, target_type, target_id, emoji) VALUES ($1, $2, $3, $4)
		ON CONFLICT DO NOTHING`, userID, string(t.Type), t.ID, emoji)
	return err
}

// InsertReactionIfAbsent 导入器用：带原始时间写入，已存在返回 false。
func (s *Store) InsertReactionIfAbsent(ctx context.Context, userID int64, t Target, emoji string, createdAt time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `
		INSERT INTO reactions (user_id, target_type, target_id, emoji, created_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT DO NOTHING`, userID, string(t.Type), t.ID, emoji, createdAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Store) RemoveReaction(ctx context.Context, userID int64, t Target, emoji string) error {
	_, err := s.db.Exec(ctx, `
		DELETE FROM reactions WHERE user_id = $1 AND target_type = $2 AND target_id = $3 AND emoji = $4`,
		userID, string(t.Type), t.ID, emoji)
	return err
}

func groupTargets(targets []Target) map[TargetType][]int64 {
	g := map[TargetType][]int64{}
	for _, t := range targets {
		g[t.Type] = append(g[t.Type], t.ID)
	}
	return g
}

// ReactionSummaries 返回每个目标的 emoji → 人数；没有任何 reaction 的目标不出现在结果里。
func (s *Store) ReactionSummaries(ctx context.Context, targets []Target) (map[Target]map[string]int, error) {
	out := map[Target]map[string]int{}
	for typ, ids := range groupTargets(targets) {
		rows, err := s.db.Query(ctx, `
			SELECT target_id, emoji, COUNT(*)
			FROM reactions WHERE target_type = $1 AND target_id = ANY($2::bigint[])
			GROUP BY target_id, emoji`, string(typ), ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var emoji string
			var n int
			if err := rows.Scan(&id, &emoji, &n); err != nil {
				rows.Close()
				return nil, err
			}
			key := Target{Type: typ, ID: id}
			if out[key] == nil {
				out[key] = map[string]int{}
			}
			out[key][emoji] = n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ViewerReactions 返回某用户在这些目标上点过的 emoji。
func (s *Store) ViewerReactions(ctx context.Context, userID int64, targets []Target) (map[Target][]string, error) {
	out := map[Target][]string{}
	for typ, ids := range groupTargets(targets) {
		rows, err := s.db.Query(ctx, `
			SELECT target_id, emoji FROM reactions
			WHERE user_id = $1 AND target_type = $2 AND target_id = ANY($3::bigint[])
			ORDER BY created_at`, userID, string(typ), ids)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var emoji string
			if err := rows.Scan(&id, &emoji); err != nil {
				rows.Close()
				return nil, err
			}
			key := Target{Type: typ, ID: id}
			out[key] = append(out[key], emoji)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
