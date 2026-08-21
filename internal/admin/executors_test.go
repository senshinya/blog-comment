package admin

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/store/storetest"
)

func TestImportExecutorCancellationPreservesPriorCommittedDiscussion(t *testing.T) {
	st := storetest.Open(t)
	secondStarted := make(chan struct{})
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			OperationName string         `json:"operationName"`
			Variables     map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode GraphQL request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		page := func(nodes any) map[string]any {
			return map[string]any{"nodes": nodes, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}}
		}
		var data any
		switch request.OperationName {
		case "Categories":
			data = map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": []any{
				map[string]any{"id": "CAT", "name": "Announcements"},
			}}}}
		case "Discussions":
			data = map[string]any{"repository": map[string]any{"discussions": page([]any{
				map[string]any{"id": "D1", "number": 1, "title": "/posts/one"},
				map[string]any{"id": "D2", "number": 2, "title": "/posts/two"},
			})}}
		case "DiscussionReactions":
			if request.Variables["id"] == "D2" {
				select {
				case <-secondStarted:
				default:
					close(secondStarted)
				}
				<-r.Context().Done()
				return
			}
			data = map[string]any{"node": map[string]any{"reactions": page([]any{})}}
		case "Comments":
			data = map[string]any{"node": map[string]any{"comments": page([]any{})}}
		default:
			t.Errorf("unexpected operation: %s", request.OperationName)
			http.Error(w, "unexpected operation", http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Errorf("encode GraphQL response: %v", err)
		}
	}))
	t.Cleanup(github.Close)

	executor, err := NewImportExecutor(st, "server-only-token", github.URL, "", discardRunnerLog())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	resultCh := make(chan error, 1)
	job := &store.AdminJob{Kind: "import_giscus", Params: map[string]any{
		"repo": "owner/repo", "categories": []any{"Announcements"}, "dry_run": false,
	}}
	var executeErr error
	var stopOnce sync.Once
	stopExecutor := func() error {
		stopOnce.Do(func() {
			cancel()
			select {
			case executeErr = <-resultCh:
			case <-time.After(3 * time.Second):
				t.Error("import executor did not stop after cancellation")
			}
		})
		return executeErr
	}
	t.Cleanup(func() { _ = stopExecutor() })
	go func() {
		_, executeErr := executor.Execute(ctx, job, ProgressSinkFunc(func(context.Context, map[string]any) error { return nil }))
		resultCh <- executeErr
	}()
	select {
	case <-secondStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("second Discussion did not start")
	}
	executeErr = stopExecutor()
	require.Error(t, executeErr)
	assert.ErrorIs(t, executeErr, context.Canceled)
	_, err = st.GetPageByKey(context.Background(), "/posts/one")
	assert.NoError(t, err, "already committed Discussion must remain")
	_, err = st.GetPageByKey(context.Background(), "/posts/two")
	assert.Error(t, err, "current Discussion must not be committed")
}

func TestRerenderExecutorCancellationRollsBackEveryHTMLUpdate(t *testing.T) {
	st := storetest.Open(t)
	owner := runnerUser(t, st, 7201)
	page, err := st.UpsertPage(context.Background(), "/rerender", "")
	require.NoError(t, err)
	first, err := st.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: owner.ID, BodyMD: "**first**", BodyHTML: "stale-first",
	})
	require.NoError(t, err)
	second, err := st.InsertComment(context.Background(), store.InsertCommentParams{
		PageID: page.ID, UserID: owner.ID, BodyMD: "**second**", BodyHTML: "stale-second",
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	sink := ProgressSinkFunc(func(context.Context, map[string]any) error {
		cancel()
		return nil
	})
	executor := NewRerenderExecutor(st)
	result, err := executor.Execute(ctx, &store.AdminJob{Kind: "rerender", Params: map[string]any{"batch": 1}}, sink)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, result)
	for id, want := range map[int64]string{first.ID: "stale-first", second.ID: "stale-second"} {
		comment, getErr := st.GetComment(context.Background(), id)
		require.NoError(t, getErr)
		assert.Equal(t, want, comment.BodyHTML)
	}
}

func TestImportExecutorBuildsBoundedClientsAndNeverPersistsToken(t *testing.T) {
	st := storetest.Open(t)
	executor, err := NewImportExecutor(st, "secret-token-fixture", "https://api.github.com/graphql", "https://blog.example.com", slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	assert.Equal(t, 60*time.Second, executor.graphQLHTTP.Timeout)
	assert.Equal(t, 10*time.Second, executor.siteHTTP.Timeout)
	assert.NotContains(t, executor.SafeConfig(), "secret-token-fixture")

	_, err = NewImportExecutor(st, "token", "https://user:password@example.com/graphql", "", discardRunnerLog())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "password")
}
