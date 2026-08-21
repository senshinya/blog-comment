package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestImportGiscus_FlagAndEnvValidation(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("GITHUB_GRAPHQL_URL", "")
	t.Setenv("SITE_ORIGIN", "")
	var out bytes.Buffer
	err := run(context.Background(), []string{"import-giscus", "--category", "Memos", "--dry-run"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--repo")

	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--dry-run"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--category")

	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GITHUB_TOKEN")

	t.Setenv("GITHUB_TOKEN", "x")
	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL")

	t.Setenv("DATABASE_URL", " \t ")
	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos"}, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL 未设置")

	err = run(context.Background(), []string{"import-giscus", "--bogus"}, &out)
	require.Error(t, err)
}

func TestImportGiscus_DryRunAgainstFakeGraphQL(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OperationName string         `json:"operationName"`
			Variables     map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode GraphQL request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		assert.Equal(t, "senshinya", req.Variables["owner"])
		assert.Equal(t, "blog", req.Variables["name"])
		var data any
		switch req.OperationName {
		case "Categories":
			data = map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": []map[string]string{{"id": "C", "name": "Memos"}}}}}
		case "Discussions":
			data = map[string]any{"repository": map[string]any{"discussions": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
				"nodes":    []map[string]any{{"id": "D1", "number": 9, "title": "memo/9"}, {"id": "D2", "number": 10, "title": "junk"}},
			}}}
		default:
			t.Errorf("unexpected GraphQL operation %q", req.OperationName)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Errorf("encode GraphQL response: %v", err)
		}
	}))
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")
	var out bytes.Buffer
	err := run(context.Background(), []string{"import-giscus", "--repo", " senshinya/blog ", "--category", "  Memos  ", "--dry-run"}, &out)
	require.NoError(t, err)
	assert.Equal(t, ""+
		`[Memos] #9 "memo/9" → /memos/9`+"\n"+
		`[Memos] #10 "junk" → 跳过（标题不符合映射规则）`+"\n"+
		"导入汇总（dry-run，未写库）：\n"+
		"  分类 Memos：发现 2，映射 1，跳过 1\n"+
		"  评论：新增 0，已存在 0\n"+
		"  用户：新增 0\n"+
		"  邮箱：public_profile 0，commit 0，未解析 0\n"+
		"  reaction：新增 0\n", out.String())
}

func TestImportGiscus_DeduplicatesCategoriesPreservingFirstOrder(t *testing.T) {
	var categoryCalls atomic.Int32
	var mu sync.Mutex
	var requestedCategoryIDs []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OperationName string         `json:"operationName"`
			Variables     map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode GraphQL request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var data any
		switch req.OperationName {
		case "Categories":
			categoryCalls.Add(1)
			data = map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": []map[string]string{
				{"id": "C-memos", "name": "Memos"},
				{"id": "C-announcements", "name": "Announcements"},
			}}}}
		case "Discussions":
			categoryID, _ := req.Variables["category"].(string)
			mu.Lock()
			requestedCategoryIDs = append(requestedCategoryIDs, categoryID)
			mu.Unlock()
			title := "memo/9"
			number := 9
			if categoryID == "C-announcements" {
				title = "/posts/hello"
				number = 10
			}
			data = map[string]any{"repository": map[string]any{"discussions": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
				"nodes":    []map[string]any{{"id": "D", "number": number, "title": title}},
			}}}
		default:
			t.Errorf("unexpected GraphQL operation %q", req.OperationName)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Errorf("encode GraphQL response: %v", err)
		}
	}))
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")
	var out bytes.Buffer

	err := run(context.Background(), []string{
		"import-giscus", "--repo", "a/b",
		"--category", " Memos ", "--category", "Announcements", "--category", "Memos",
		"--dry-run",
	}, &out)
	require.NoError(t, err)
	assert.Equal(t, int32(1), categoryCalls.Load())
	mu.Lock()
	assert.Equal(t, []string{"C-memos", "C-announcements"}, requestedCategoryIDs)
	mu.Unlock()
	assert.Equal(t, 1, strings.Count(out.String(), "[Memos]"))
	assert.Equal(t, 1, strings.Count(out.String(), "[Announcements]"))
	assert.Equal(t, 1, strings.Count(out.String(), "分类 Memos："))
	assert.Equal(t, 1, strings.Count(out.String(), "分类 Announcements："))
}

func TestValidateGraphQLEndpoint(t *testing.T) {
	t.Run("accepts HTTPS and explicit loopback HTTP", func(t *testing.T) {
		for _, endpoint := range []string{
			importer.DefaultGitHubGraphQLURL,
			"https://github.example/api/graphql",
			"http://localhost:8080/graphql",
			"http://127.0.0.1:8080/graphql",
			"http://[::1]:8080/graphql",
		} {
			t.Run(endpoint, func(t *testing.T) {
				actual, err := importer.ValidateGraphQLEndpoint(endpoint)
				require.NoError(t, err)
				assert.Equal(t, endpoint, actual)
			})
		}
	})

	t.Run("rejects malformed and credential-bearing endpoints without echoing them", func(t *testing.T) {
		for _, endpoint := range []string{
			"http://github.example/graphql",
			"//github.example/graphql",
			"graphql",
			"ftp://github.example/graphql",
			"https://user:endpoint-secret@github.example/graphql",
			"https://github.example/graphql?token=endpoint-secret",
			"https://github.example/graphql?",
			"https://github.example/graphql#endpoint-secret",
			"https://github.example:0/graphql",
			"https://github.example:65536/graphql",
			"https://github.example:/graphql",
			" https://github.example/graphql",
		} {
			t.Run(endpoint, func(t *testing.T) {
				_, err := importer.ValidateGraphQLEndpoint(endpoint)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "GITHUB_GRAPHQL_URL")
				assert.NotContains(t, err.Error(), "endpoint-secret")
			})
		}
	})
}

func TestImportGiscus_ValidationOrderAndUnexpectedArguments(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("GITHUB_GRAPHQL_URL", "http://not-loopback.invalid/graphql")
	t.Setenv("SITE_ORIGIN", "")

	err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DATABASE_URL")

	err = run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run", "extra"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "多余参数")
}

func TestImportGiscus_InvalidTokenWhitespaceIsRejected(t *testing.T) {
	var calls atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer gh.Close()
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")

	for _, token := range []string{" \t ", " token", "token ", "token value", "token\nvalue"} {
		t.Setenv("GITHUB_TOKEN", token)
		err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, io.Discard)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GITHUB_TOKEN")
	}
	assert.Equal(t, int32(0), calls.Load())
}

func TestImportGiscus_RejectsCredentialBearingEndpointBeforeRequest(t *testing.T) {
	const endpointSecret = "endpoint-secret"
	var calls atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", "github-token")
	t.Setenv("GITHUB_GRAPHQL_URL", strings.Replace(gh.URL, "http://", "http://user:"+endpointSecret+"@", 1))
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")

	err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GITHUB_GRAPHQL_URL")
	assert.NotContains(t, err.Error(), endpointSecret)
	assert.Equal(t, int32(0), calls.Load())
}

func TestImportGiscus_InvalidSiteOriginFailsBeforeGraphQL(t *testing.T) {
	var calls atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "https://site.example/path?secret=value")

	err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, io.Discard)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SiteOrigin")
	assert.Equal(t, int32(0), calls.Load())
}

func TestImportGiscus_DatabaseErrorDoesNotLeakConfiguration(t *testing.T) {
	const secret = "database-error-secret"
	t.Setenv("GITHUB_TOKEN", "github-token")
	t.Setenv("GITHUB_GRAPHQL_URL", "")
	t.Setenv("DATABASE_URL", "postgres://db.example.invalid/blog?connect_timeout="+secret)
	t.Setenv("SITE_ORIGIN", "")

	err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos"}, io.Discard)
	require.Error(t, err)
	assert.Equal(t, "连接数据库失败（检查 DATABASE_URL 与数据库状态）", err.Error())
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "db.example.invalid")
	assert.NotContains(t, err.Error(), "connect_timeout")
}

func TestImportGiscus_DatabaseContextCancellationIsPreservedWithoutConfig(t *testing.T) {
	const secret = "database-password-secret"
	t.Setenv("GITHUB_TOKEN", "github-token")
	t.Setenv("GITHUB_GRAPHQL_URL", "")
	t.Setenv("DATABASE_URL", "postgres://user:"+secret+"@127.0.0.1:1/blog?sslmode=disable&application_name=private-app")
	t.Setenv("SITE_ORIGIN", "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := run(ctx, []string{"import-giscus", "--repo", "a/b", "--category", "Memos"}, io.Discard)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "private-app")
	assert.NotContains(t, err.Error(), "127.0.0.1")
}

func TestImportGiscus_RefusesRedirectWithoutExposingToken(t *testing.T) {
	const token = "redirect-secret-token"
	var targetCalls atomic.Int32
	var targetAuthorization atomic.Value
	targetAuthorization.Store("")
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		targetAuthorization.Store(r.Header.Get("Authorization"))
	}))
	defer target.Close()

	var sourceAuthorization atomic.Value
	sourceAuthorization.Store("")
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceAuthorization.Store(r.Header.Get("Authorization"))
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	t.Setenv("GITHUB_TOKEN", token)
	t.Setenv("GITHUB_GRAPHQL_URL", source.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")
	var out bytes.Buffer
	err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, &out)
	require.Error(t, err)
	assert.Equal(t, "Bearer "+token, sourceAuthorization.Load())
	assert.Equal(t, int32(0), targetCalls.Load())
	assert.Empty(t, targetAuthorization.Load())
	assert.NotContains(t, err.Error(), token)
	assert.NotContains(t, out.String(), token)
}

func TestImportGiscus_DoesNotLeakTokenFromRemoteErrors(t *testing.T) {
	const token = "remote-error-secret-token"
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]any{
			"errors": []map[string]string{{"message": "remote reflected " + token}},
		}); err != nil {
			t.Errorf("encode GraphQL response: %v", err)
		}
	}))
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", token)
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")
	var out bytes.Buffer
	err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, &out)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), token)
	assert.Contains(t, err.Error(), "GitHub GraphQL Categories 请求失败")
	assert.NotContains(t, out.String(), token)
}

func TestImportGiscus_PropagatesSummaryWriterError(t *testing.T) {
	gh := newDryRunGraphQLServer(t)
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")
	out := &failOnWrite{failAt: 2}

	err := run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "写导入汇总")
}

func TestImportGiscus_NilStdoutUsesDiscard(t *testing.T) {
	gh := newDryRunGraphQLServer(t)
	defer gh.Close()
	t.Setenv("GITHUB_TOKEN", "tok")
	t.Setenv("GITHUB_GRAPHQL_URL", gh.URL)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("SITE_ORIGIN", "")

	assert.NotPanics(t, func() {
		require.NoError(t, run(context.Background(), []string{"import-giscus", "--repo", "a/b", "--category", "Memos", "--dry-run"}, nil))
	})
}

func newDryRunGraphQLServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OperationName string `json:"operationName"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode GraphQL request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var data any
		switch req.OperationName {
		case "Categories":
			data = map[string]any{"repository": map[string]any{"discussionCategories": map[string]any{"nodes": []map[string]string{{"id": "C", "name": "Memos"}}}}}
		case "Discussions":
			data = map[string]any{"repository": map[string]any{"discussions": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
				"nodes":    []map[string]any{{"id": "D1", "number": 9, "title": "memo/9"}},
			}}}
		default:
			t.Errorf("unexpected GraphQL operation %q", req.OperationName)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Errorf("encode GraphQL response: %v", err)
		}
	}))
}

type failOnWrite struct {
	calls  int
	failAt int
}

func (w *failOnWrite) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == w.failAt {
		return 0, errors.New("sentinel writer failure")
	}
	return len(p), nil
}
