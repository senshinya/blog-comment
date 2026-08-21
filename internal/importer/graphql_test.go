package importer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestGraphQLClient_DoSendsRequestAndDecodesData(t *testing.T) {
	t.Parallel()

	type requestBody struct {
		Query         string         `json:"query"`
		Variables     map[string]any `json:"variables"`
		OperationName string         `json:"operationName"`
	}
	type seenRequest struct {
		method, auth, contentType, accept string
		body                              requestBody
		decodeErr                         error
	}
	seen := make(chan seenRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body requestBody
		decodeErr := json.NewDecoder(r.Body).Decode(&body)
		seen <- seenRequest{
			method:      r.Method,
			auth:        r.Header.Get("Authorization"),
			contentType: r.Header.Get("Content-Type"),
			accept:      r.Header.Get("Accept"),
			body:        body,
			decodeErr:   decodeErr,
		}
		_, _ = io.WriteString(w, `{"data":{"viewer":{"login":"me"}}}`)
	}))
	defer srv.Close()

	c := &importer.GraphQLClient{Endpoint: srv.URL, Token: "tok", HTTP: srv.Client()}
	var out struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	require.NoError(t, c.Do(
		context.Background(),
		"ViewerLogin",
		"query ViewerLogin($first: Int!) { viewer { login } }",
		map[string]any{"first": 1},
		&out,
	))

	assert.Equal(t, "me", out.Viewer.Login)
	request := <-seen
	require.NoError(t, request.decodeErr)
	assert.Equal(t, http.MethodPost, request.method)
	assert.Equal(t, "Bearer tok", request.auth)
	assert.Equal(t, "application/json", request.contentType)
	assert.Equal(t, "application/json", request.accept)
	assert.Equal(t, "ViewerLogin", request.body.OperationName)
	assert.Equal(t, "query ViewerLogin($first: Int!) { viewer { login } }", request.body.Query)
	assert.Equal(t, float64(1), request.body.Variables["first"])
}

func TestGraphQLClient_DoUsesDefaultHTTPClientWhenNil(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"ok":true}}`)
	}))
	defer srv.Close()

	c := &importer.GraphQLClient{Endpoint: srv.URL, Token: "tok"}
	var out struct {
		OK bool `json:"ok"`
	}
	require.NoError(t, c.Do(context.Background(), "DefaultClient", "query DefaultClient { ok }", nil, &out))
	assert.True(t, out.OK)
}

func TestGraphQLClient_DoAggregatesGraphQLErrors(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"partial":true},"errors":[{"message":"Could not resolve"},{"message":"second"}]}`)
	}))
	defer srv.Close()

	c := &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}
	err := c.Do(context.Background(), "GqlErr", "query GqlErr { partial }", nil, &struct{}{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GraphQL GqlErr")
	assert.Contains(t, err.Error(), "Could not resolve; second")
}

func TestGraphQLClient_DoBoundsGraphQLErrorCount(t *testing.T) {
	t.Parallel()

	messages := make([]string, 100)
	for i := range messages {
		messages[i] = "REPEATED"
	}
	err := doGraphQLError(t, "ManyErrors", messages)

	require.Error(t, err)
	assert.LessOrEqual(t, len(err.Error()), 2048)
	assert.LessOrEqual(t, strings.Count(err.Error(), "REPEATED"), 8)
	assert.Contains(t, err.Error(), "more GraphQL errors")
}

func TestGraphQLClient_DoBoundsAndSanitizesGraphQLErrorMessage(t *testing.T) {
	t.Parallel()

	message := "line1\r\nline2\t\x00" + strings.Repeat("界", 1_000) + "TAIL_SECRET"
	err := doGraphQLError(t, "LongError", []string{message})

	require.Error(t, err)
	assert.LessOrEqual(t, len(err.Error()), 320)
	assert.Contains(t, err.Error(), "line1  line2  ")
	assert.NotContains(t, err.Error(), "TAIL_SECRET")
	assert.True(t, utf8.ValidString(err.Error()))
	for _, r := range err.Error() {
		assert.False(t, unicode.IsControl(r), "error contains control rune %U", r)
		assert.False(t, unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r), "error contains line separator %U", r)
	}
}

func TestGraphQLClient_DoBoundsTotalGraphQLErrorText(t *testing.T) {
	t.Parallel()

	messages := make([]string, 8)
	for i := range messages {
		messages[i] = strings.Repeat("x", 1_000)
	}
	err := doGraphQLError(t, "TotalBound", messages)

	require.Error(t, err)
	assert.LessOrEqual(t, len(err.Error()), 2048)
	assert.Contains(t, err.Error(), "[truncated]")
}

func TestGraphQLClient_DoReportsBoundedHTTPError(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, strings.Repeat("界", 100)+"TAIL_SECRET")
	}))
	defer srv.Close()

	c := &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}
	err := c.Do(context.Background(), "Boom", "query Boom { boom }", nil, &struct{}{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 502")
	assert.True(t, utf8.ValidString(err.Error()))
	assert.NotContains(t, err.Error(), "TAIL_SECRET")
}

func TestGraphQLClient_DoRejectsMalformedJSON(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":`)
	}))
	defer srv.Close()

	c := &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}
	err := c.Do(context.Background(), "Malformed", "query Malformed { viewer { login } }", nil, &struct{}{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GraphQL Malformed")
	assert.Contains(t, err.Error(), "解析响应")
}

func TestGraphQLClient_DoRejectsNullData(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":null}`)
	}))
	defer srv.Close()

	c := &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}
	err := c.Do(context.Background(), "NullData", "query NullData { viewer { login } }", nil, &struct{}{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "响应没有 data")
}

func TestGraphQLClient_DoWrapsDataDecodeError(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"count":"not-a-number"}}`)
	}))
	defer srv.Close()

	c := &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}
	var out struct {
		Count int `json:"count"`
	}
	err := c.Do(context.Background(), "Decode", "query Decode { count }", nil, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GraphQL Decode")
	assert.Contains(t, err.Error(), "解码 data")
}

func TestGraphQLClient_DoPropagatesContextCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := &importer.GraphQLClient{Endpoint: "http://127.0.0.1:1", HTTP: http.DefaultClient}
	err := c.Do(ctx, "Cancelled", "query Cancelled { viewer { login } }", nil, &struct{}{})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestGraphQLClient_DoRejectsResponseOver16MiB(t *testing.T) {
	t.Parallel()

	const maxResponseBytes = 16 << 20
	client := &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(make([]byte, maxResponseBytes+1))),
			Header:     make(http.Header),
		}, nil
	})}
	c := &importer.GraphQLClient{Endpoint: "https://example.invalid/graphql", HTTP: client}
	err := c.Do(context.Background(), "Huge", "query Huge { viewer { login } }", nil, &struct{}{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "16 MiB")
}

func TestGraphQLClient_DoRejectsInvalidEndpoint(t *testing.T) {
	t.Parallel()

	c := &importer.GraphQLClient{Endpoint: "://bad endpoint", HTTP: http.DefaultClient}
	err := c.Do(context.Background(), "BadEndpoint", "query BadEndpoint { viewer { login } }", nil, &struct{}{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GraphQL BadEndpoint")
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func doGraphQLError(t *testing.T, operation string, messages []string) error {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		graphQLErrors := make([]map[string]string, len(messages))
		for i, message := range messages {
			graphQLErrors[i] = map[string]string{"message": message}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":   nil,
			"errors": graphQLErrors,
		})
	}))
	t.Cleanup(srv.Close)

	c := &importer.GraphQLClient{Endpoint: srv.URL, HTTP: srv.Client()}
	return c.Do(context.Background(), operation, "query "+operation+" { viewer { login } }", nil, &struct{}{})
}

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	resp, err := f(req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("nil response")
	}
	return resp, nil
}
