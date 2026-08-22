package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// notificationStateAdvisoryKey serializes subscription/global-mail state with recipient selection.
// It deliberately does not reuse row locks held by comment creation, avoiding cross-user lock inversion.
const notificationStateAdvisoryKey int64 = 0x62635f6e6f746966

func requireSubscriptionTx(s *Store, method string) error {
	if _, ok := s.db.(pgx.Tx); !ok {
		return errors.New(method + " 必须在 Store.Tx 内调用")
	}
	return nil
}

func (s *Store) lockNotificationState(ctx context.Context) error {
	if err := requireSubscriptionTx(s, "lockNotificationState"); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, notificationStateAdvisoryKey)
	return err
}

// LockNotificationState establishes the single notification-state lock order for callers
// that also need user, subscription, or outbox row locks. It must be the first lock in a
// transaction so notification preference changes cannot deadlock recipient selection.
func (s *Store) LockNotificationState(ctx context.Context) error {
	return s.lockNotificationState(ctx)
}

// SetPageSubscription 把订阅设置为调用方给出的最终状态。写操作必须与调用方事务绑定。
func (s *Store) SetPageSubscription(ctx context.Context, userID, pageID int64, subscribed bool) error {
	if err := requireSubscriptionTx(s, "SetPageSubscription"); err != nil {
		return err
	}
	if err := s.lockNotificationState(ctx); err != nil {
		return err
	}
	if subscribed {
		_, err := s.db.Exec(ctx, `
			INSERT INTO page_subscriptions (user_id, page_id)
			VALUES ($1, $2)
			ON CONFLICT (user_id, page_id) DO NOTHING`, userID, pageID)
		return err
	}
	_, err := s.db.Exec(ctx, `DELETE FROM page_subscriptions WHERE user_id = $1 AND page_id = $2`, userID, pageID)
	return err
}

func (s *Store) IsPageSubscribed(ctx context.Context, userID, pageID int64) (bool, error) {
	var subscribed bool
	err := s.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM page_subscriptions WHERE user_id = $1 AND page_id = $2
		)`, userID, pageID).Scan(&subscribed)
	return subscribed, err
}

// LockPageSubscribers 按用户 ID 锁定页面订阅及用户状态，供事务内收件人选择使用。
func (s *Store) LockPageSubscribers(ctx context.Context, pageID, excludeUserID int64) ([]User, error) {
	if err := requireSubscriptionTx(s, "LockPageSubscribers"); err != nil {
		return nil, err
	}
	if err := s.lockNotificationState(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT `+userCols("u")+`
		FROM page_subscriptions ps
		JOIN users u ON u.id = ps.user_id
		WHERE ps.page_id = $1 AND ps.user_id <> $2
		ORDER BY u.id
		FOR SHARE OF ps, u`, pageID, excludeUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []User{}
	for rows.Next() {
		var user User
		if err := rows.Scan(user.scanDests()...); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// CancelPageSubscriptionMail 取消某用户在某页面尚未发送的订阅邮件；已发送记录保持不变。
func (s *Store) CancelPageSubscriptionMail(ctx context.Context, userID, pageID int64) error {
	if err := requireSubscriptionTx(s, "CancelPageSubscriptionMail"); err != nil {
		return err
	}
	if err := s.lockNotificationState(ctx); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `
		UPDATE email_outbox
		SET status = 'cancelled'
		WHERE recipient_user_id = $1
		  AND subscription_page_id = $2
		  AND kind = 'page_subscription'
		  AND status IN ('pending', 'dead')`, userID, pageID)
	return err
}
