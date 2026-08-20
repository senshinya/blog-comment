package store_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func hash(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }

func TestSession_CreateGetExtendDelete(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	now := time.Now()

	require.NoError(t, s.CreateSession(ctx, hash("tok"), u.ID, now.Add(time.Hour)))

	sess, user, err := s.GetSession(ctx, hash("tok"), now)
	require.NoError(t, err)
	assert.Equal(t, u.ID, sess.UserID)
	assert.Equal(t, u.ID, user.ID)
	assert.Equal(t, "user1", user.Login)

	// 过期后取不到
	_, _, err = s.GetSession(ctx, hash("tok"), now.Add(2*time.Hour))
	assert.True(t, errors.Is(err, apperr.ErrNotFound))

	require.NoError(t, s.ExtendSession(ctx, hash("tok"), now.Add(3*time.Hour)))
	_, _, err = s.GetSession(ctx, hash("tok"), now.Add(2*time.Hour))
	require.NoError(t, err)

	require.NoError(t, s.DeleteSession(ctx, hash("tok")))
	_, _, err = s.GetSession(ctx, hash("tok"), now)
	assert.True(t, errors.Is(err, apperr.ErrNotFound))

	// 删除不存在的会话不报错
	require.NoError(t, s.DeleteSession(ctx, hash("nope")))
	assert.True(t, errors.Is(s.ExtendSession(ctx, hash("nope"), now), apperr.ErrNotFound))
}

func TestSession_DeleteExpired(t *testing.T) {
	s := storetest.Open(t)
	ctx := context.Background()
	u := mkUser(t, s, 1)
	now := time.Now()
	require.NoError(t, s.CreateSession(ctx, hash("old"), u.ID, now.Add(-time.Minute)))
	require.NoError(t, s.CreateSession(ctx, hash("new"), u.ID, now.Add(time.Minute)))

	n, err := s.DeleteExpiredSessions(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	_, _, err = s.GetSession(ctx, hash("new"), now)
	require.NoError(t, err)
}
