package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestPageSubscription_IdempotentMutationAndStableLock(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	page := mkPage(t, s, "/subscriptions")
	first := mkUser(t, s, 8101)
	second := mkUser(t, s, 8102)

	require.Error(t, s.SetPageSubscription(ctx, first.ID, page.ID, true))
	_, err := s.LockPageSubscribers(ctx, page.ID, 0)
	require.Error(t, err)

	require.NoError(t, s.Tx(ctx, func(tx *store.Store) error {
		for range 2 {
			if err := tx.SetPageSubscription(ctx, second.ID, page.ID, true); err != nil {
				return err
			}
			if err := tx.SetPageSubscription(ctx, first.ID, page.ID, true); err != nil {
				return err
			}
		}
		users, err := tx.LockPageSubscribers(ctx, page.ID, second.ID)
		require.NoError(t, err)
		require.Len(t, users, 1)
		assert.Equal(t, first.ID, users[0].ID)
		assert.Nil(t, users[0].Email, "没有邮箱也可以保留订阅状态")
		return nil
	}))

	subscribed, err := s.IsPageSubscribed(ctx, first.ID, page.ID)
	require.NoError(t, err)
	assert.True(t, subscribed)

	require.NoError(t, s.Tx(ctx, func(tx *store.Store) error {
		return tx.SetPageSubscription(ctx, first.ID, page.ID, false)
	}))
	subscribed, err = s.IsPageSubscribed(ctx, first.ID, page.ID)
	require.NoError(t, err)
	assert.False(t, subscribed)
}

func TestPageSubscription_CancelUnsentMailOnly(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	page := mkPage(t, s, "/subscription-cancel")
	user := mkUser(t, s, 8110)
	comment, err := s.InsertComment(ctx, store.InsertCommentParams{
		PageID: page.ID, UserID: user.ID, BodyMD: "x", BodyHTML: "<p>x</p>",
	})
	require.NoError(t, err)
	for _, status := range []string{"pending", "dead", "sent"} {
		ok, enqueueErr := s.EnqueueEmail(ctx, store.EnqueueEmailParams{
			ToEmail: status + "@example.com", Subject: "x", BodyText: "x", BodyHTML: "x",
			Kind: "page_subscription", CommentID: &comment.ID, RecipientUserID: &user.ID,
			SubscriptionPageID: &page.ID, NextAttemptAt: time.Now(),
		})
		require.NoError(t, enqueueErr)
		require.True(t, ok)
		if status == "dead" {
			emails, listErr := s.ListOutboxByComment(ctx, comment.ID)
			require.NoError(t, listErr)
			require.NoError(t, s.MarkEmailFailed(ctx, emails[len(emails)-1].ID, "terminal", time.Now(), true))
		}
		if status == "sent" {
			emails, listErr := s.ListOutboxByComment(ctx, comment.ID)
			require.NoError(t, listErr)
			require.NoError(t, s.MarkEmailSent(ctx, emails[len(emails)-1].ID, time.Now()))
		}
	}

	require.Error(t, s.CancelPageSubscriptionMail(ctx, user.ID, page.ID))
	require.NoError(t, s.Tx(ctx, func(tx *store.Store) error {
		return tx.CancelPageSubscriptionMail(ctx, user.ID, page.ID)
	}))
	emails, err := s.ListOutboxByComment(ctx, comment.ID)
	require.NoError(t, err)
	statuses := map[string]string{}
	for _, email := range emails {
		statuses[email.ToEmail] = email.Status
	}
	assert.Equal(t, "cancelled", statuses["pending@example.com"])
	assert.Equal(t, "cancelled", statuses["dead@example.com"])
	assert.Equal(t, "sent", statuses["sent@example.com"])
}
