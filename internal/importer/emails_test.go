package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type commitEmailsRequest struct {
	Query         string         `json:"query"`
	Variables     map[string]any `json:"variables"`
	OperationName string         `json:"operationName"`
}

// commitEmailsResponse mirrors the part of GitHub's CommitEmails response used by the resolver.
// A nil repository represents a repository without a default branch.
func commitEmailsResponse(repositories ...[]string) map[string]any {
	nodes := make([]any, 0, len(repositories))
	for _, emails := range repositories {
		if emails == nil {
			nodes = append(nodes, map[string]any{"defaultBranchRef": nil})
			continue
		}
		commits := make([]any, 0, len(emails))
		for _, email := range emails {
			commits = append(commits, map[string]any{"author": map[string]any{"email": email}})
		}
		nodes = append(nodes, map[string]any{
			"defaultBranchRef": map[string]any{
				"target": map[string]any{
					"history": map[string]any{"nodes": commits},
				},
			},
		})
	}
	return map[string]any{
		"data": map[string]any{
			"user": map[string]any{
				"repositories": map[string]any{"nodes": nodes},
			},
		},
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestEmailResolver_PublicProfileIsTrimmedPreferredAndCached(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "public email must not issue a request", http.StatusInternalServerError)
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, Token: "secret-token", HTTP: srv.Client()}, discardLogger())
	got := resolver.Resolve(context.Background(), ghUser{ID: "U1", Login: "alice", Email: "  Public@Example.COM  "})

	require.NotNil(t, got.Email)
	require.NotNil(t, got.Source)
	assert.Equal(t, "Public@Example.COM", *got.Email)
	assert.Equal(t, "public_profile", *got.Source)
	assert.Zero(t, calls.Load())

	got = resolver.Resolve(context.Background(), ghUser{ID: "different", Login: "alice", Email: "changed@example.com"})
	require.NotNil(t, got.Email)
	assert.Equal(t, "Public@Example.COM", *got.Email, "the first result is cached by login")
	assert.Zero(t, calls.Load())
}

func TestEmailResolver_CommitQueryAndVariables(t *testing.T) {
	request := make(chan commitEmailsRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body commitEmailsRequest
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		request <- body
		assert.NoError(t, json.NewEncoder(w).Encode(commitEmailsResponse([]string{"author@example.com"})))
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, Token: "secret-token", HTTP: srv.Client()}, discardLogger())
	got := resolver.Resolve(context.Background(), ghUser{ID: "U_node", Login: "octocat"})

	require.NotNil(t, got.Email)
	assert.Equal(t, "author@example.com", *got.Email)
	seen := <-request
	assert.Equal(t, "CommitEmails", seen.OperationName)
	assert.Equal(t, "octocat", seen.Variables["login"])
	assert.Equal(t, "U_node", seen.Variables["id"])
	for _, fragment := range []string{
		"query CommitEmails($login: String!, $id: ID!)",
		"user(login: $login)",
		"repositories(first: 10",
		"orderBy: {field: PUSHED_AT, direction: DESC}",
		"ownerAffiliations: OWNER",
		"isFork: false",
		"history(first: 30, author: {id: $id})",
		"nodes { author { email } }",
	} {
		assert.Contains(t, seen.Query, fragment)
	}
}

func TestEmailResolver_CommitModeNormalizesBeforeCountingAndFiltersNoreply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		response := commitEmailsResponse(
			[]string{" winner@Example.COM ", "123@USERS.NOREPLY.GITHUB.COM", "", "other@example.com"},
			[]string{"winner@example.com"},
			nil,
		)
		assert.NoError(t, json.NewEncoder(w).Encode(response))
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, discardLogger())
	got := resolver.Resolve(context.Background(), ghUser{ID: "U2", Login: "winner"})

	require.NotNil(t, got.Email)
	require.NotNil(t, got.Source)
	assert.Equal(t, "winner@example.com", *got.Email)
	assert.Equal(t, "commit", *got.Source)
}

func TestEmailResolver_CommitModePreservesLocalPartCaseAndNormalizesDomain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		response := commitEmailsResponse([]string{
			" CaseSensitive@EXAMPLE.COM ",
			"CaseSensitive@example.com",
			"casesensitive@example.com",
		})
		assert.NoError(t, json.NewEncoder(w).Encode(response))
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, discardLogger())
	got := resolver.Resolve(context.Background(), ghUser{ID: "U-case", Login: "case-sensitive"})

	require.NotNil(t, got.Email)
	require.NotNil(t, got.Source)
	assert.Equal(t, "CaseSensitive@example.com", *got.Email)
	assert.Equal(t, "commit", *got.Source)
}

func TestEmailResolver_CommitTieUsesLexicographicallySmallestAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		assert.NoError(t, json.NewEncoder(w).Encode(commitEmailsResponse([]string{"z@example.com", "a@EXAMPLE.COM"})))
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, discardLogger())
	got := resolver.Resolve(context.Background(), ghUser{ID: "U3", Login: "tie"})

	require.NotNil(t, got.Email)
	assert.Equal(t, "a@example.com", *got.Email)
}

func TestEmailResolver_UnresolvedResultIsCached(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		assert.NoError(t, json.NewEncoder(w).Encode(commitEmailsResponse(
			[]string{"", "  ", "7@users.noreply.github.com", "8@USERS.NOREPLY.GITHUB.COM"},
			nil,
		)))
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, discardLogger())
	for range 2 {
		got := resolver.Resolve(context.Background(), ghUser{ID: "U4", Login: "no-email"})
		assert.Nil(t, got.Email)
		assert.Nil(t, got.Source)
	}
	assert.Equal(t, int32(1), calls.Load())
}

func TestEmailResolver_NoRepositoriesLeavesEmailUnresolved(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		assert.NoError(t, json.NewEncoder(w).Encode(commitEmailsResponse()))
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, discardLogger())
	got := resolver.Resolve(context.Background(), ghUser{ID: "U-empty", Login: "no-repositories"})

	assert.Nil(t, got.Email)
	assert.Nil(t, got.Source)
}

func TestEmailResolver_GraphQLErrorWarnsWithoutLeakingSecretsAndIsCached(t *testing.T) {
	const (
		privateEmail = "private@example.com"
		token        = "github_pat_do-not-log"
	)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"data":null,"errors":[{"message":"lookup failed for `+privateEmail+` with `+token+`"}]}`)
	}))
	defer srv.Close()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, Token: token, HTTP: srv.Client()}, logger)
	for range 2 {
		got := resolver.Resolve(context.Background(), ghUser{ID: "U5", Login: "safe-login"})
		assert.Nil(t, got.Email)
		assert.Nil(t, got.Source)
	}

	assert.Equal(t, int32(1), calls.Load(), "errors are cached for the login")
	assert.Equal(t, 1, strings.Count(logs.String(), "WARN"))
	assert.Contains(t, logs.String(), "WARN")
	assert.Contains(t, logs.String(), "safe-login")
	assert.NotContains(t, logs.String(), privateEmail)
	assert.NotContains(t, logs.String(), token)
}

func TestEmailResolver_CanceledLookupIsCached(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		assert.NoError(t, json.NewEncoder(w).Encode(commitEmailsResponse([]string{"late@example.com"})))
	}))
	defer srv.Close()

	resolver := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := resolver.Resolve(ctx, ghUser{ID: "U6", Login: "cancelled"})
	assert.Nil(t, got.Email)

	got = resolver.Resolve(context.Background(), ghUser{ID: "U6", Login: "cancelled"})
	assert.Nil(t, got.Email)
	assert.Zero(t, calls.Load(), "the canceled result is cached instead of being retried")
}

func TestEmailResolver_InvalidInputsDoNotPanicOrIssueRequests(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
	}))
	defer srv.Close()

	withNilLogger := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, nil)
	got := withNilLogger.Resolve(context.Background(), ghUser{Login: "public", Email: "public@example.com"})
	require.NotNil(t, got.Email)

	withoutClient := newEmailResolver(nil, discardLogger())
	got = withoutClient.Resolve(context.Background(), ghUser{ID: "U7", Login: "no-client"})
	assert.Nil(t, got.Email)
	assert.Nil(t, got.Source)

	withLogger := newEmailResolver(&GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}, discardLogger())
	got = withLogger.Resolve(context.Background(), ghUser{ID: "U8", Login: " "})
	assert.Nil(t, got.Email)
	assert.Nil(t, got.Source)
	assert.Zero(t, calls.Load())
}

func TestUserFragmentContainsFieldsConsumedByTask13(t *testing.T) {
	assert.Equal(t, `fragment UserFields on User { id databaseId login name avatarUrl email }`, userFragment)
}
