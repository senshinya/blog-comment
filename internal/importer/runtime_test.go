package importer_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestValidateGraphQLEndpointAcceptsHTTPSAndLoopbackHTTP(t *testing.T) {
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
}

func TestValidateGraphQLEndpointRejectsUnsafeValuesWithoutEcho(t *testing.T) {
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
}

func TestNewGraphQLHTTPClientHasTimeoutAndRefusesRedirect(t *testing.T) {
	var targetCalls int
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		targetCalls++
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	client := importer.NewGraphQLHTTPClient()
	assert.Equal(t, 60*time.Second, client.Timeout)
	response, err := client.Get(source.URL)
	require.NoError(t, err)
	defer response.Body.Close()
	assert.Equal(t, http.StatusTemporaryRedirect, response.StatusCode)
	assert.Zero(t, targetCalls)
}
