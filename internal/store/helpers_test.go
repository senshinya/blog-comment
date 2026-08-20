package store_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
)

func ptr[T any](v T) *T { return &v }

func mkUser(t *testing.T, s *store.Store, githubID int64) *store.User {
	t.Helper()
	u, err := s.UpsertUserFromOAuth(context.Background(), store.UpsertUserParams{
		GitHubID:  githubID,
		Login:     fmt.Sprintf("user%d", githubID),
		Name:      fmt.Sprintf("User %d", githubID),
		AvatarURL: fmt.Sprintf("https://avatars.example.com/%d", githubID),
	})
	require.NoError(t, err)
	return u
}

func mkPage(t *testing.T, s *store.Store, key string) *store.Page {
	t.Helper()
	p, err := s.UpsertPage(context.Background(), key, "标题 "+key)
	require.NoError(t, err)
	return p
}
