package importer_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/senshinya/blog-comment/internal/importer"
	"github.com/stretchr/testify/assert"
)

func TestFetchOGTitleExtractsMetaVariants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "property before content and entities",
			body: `<html><head><meta property="og:title" content=" 你好 &amp; 世界 "></head></html>`,
			want: "你好 & 世界",
		},
		{
			name: "content before property and single quotes",
			body: `<html><head><meta content='Reversed' property='og:title'></head></html>`,
			want: "Reversed",
		},
		{
			name: "case whitespace and unquoted attributes",
			body: `<HTML><HEAD><META CONTENT = Unquoted PROPERTY = OG:TITLE></HEAD></HTML>`,
			want: "Unquoted",
		},
		{
			name: "quoted greater-than and numeric entity",
			body: `<meta content="A > B &#x26; C" property="og:title">`,
			want: "A > B & C",
		},
		{
			name: "first matching meta wins",
			body: `<meta property="og:title" content="First"><meta property="og:title" content="Second">`,
			want: "First",
		},
		{
			name: "ordinary title is ignored",
			body: `<html><head><title>no og</title></head></html>`,
		},
		{
			name: "attribute suffix is not property",
			body: `<meta data-property="og:title" content="wrong">`,
		},
		{
			name: "comment markup is ignored",
			body: `<!-- <meta property="og:title" content="wrong"> -->`,
		},
		{
			name: "script text is ignored",
			body: `<script>const example = '<meta property="og:title" content="wrong">';</script>`,
		},
		{
			name: "stray less-than text does not consume following meta",
			body: `text < 2 <meta property="og:title" content="Good">`,
			want: "Good",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: ogTitleRoundTripper(func(req *http.Request) (*http.Response, error) {
				return ogTitleResponse(http.StatusOK, io.NopCloser(strings.NewReader(tt.body))), nil
			})}

			assert.Equal(t, tt.want, importer.FetchOGTitle(context.Background(), client, "https://example.test/page"))
		})
	}
}

func TestFetchOGTitleSendsGETWithUserAgent(t *testing.T) {
	t.Parallel()

	seen := make(chan *http.Request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen <- req.Clone(req.Context())
		_, _ = io.WriteString(w, `<meta property="og:title" content="Network">`)
	}))
	defer srv.Close()

	assert.Equal(t, "Network", importer.FetchOGTitle(context.Background(), srv.Client(), srv.URL+"/post"))
	req := <-seen
	assert.Equal(t, http.MethodGet, req.Method)
	assert.Equal(t, "/post", req.URL.Path)
	assert.Equal(t, "blog-comment-importer", req.Header.Get("User-Agent"))
}

func TestFetchOGTitleReadsAtMost256KiBAndClosesBody(t *testing.T) {
	t.Parallel()

	const maxBytes = 256 << 10
	body := &trackingReadCloser{Reader: bytes.NewReader(append(
		bytes.Repeat([]byte("x"), maxBytes),
		[]byte(`<meta property="og:title" content="too late">`)...,
	))}
	client := &http.Client{Transport: ogTitleRoundTripper(func(*http.Request) (*http.Response, error) {
		return ogTitleResponse(http.StatusOK, body), nil
	})}

	assert.Empty(t, importer.FetchOGTitle(context.Background(), client, "https://example.test/big"))
	assert.Equal(t, int64(maxBytes), body.bytesRead.Load())
	assert.True(t, body.closed.Load())
}

func TestFetchOGTitleAcceptsEarlyTitleWhenCutoffSplitsLaterUTF8(t *testing.T) {
	t.Parallel()

	const maxBytes = 256 << 10
	earlyMeta := []byte(`<meta property="og:title" content="Early">`)
	page := append(earlyMeta, bytes.Repeat([]byte("x"), maxBytes-len(earlyMeta)-1)...)
	page = append(page, []byte("界")...)
	body := &trackingReadCloser{Reader: bytes.NewReader(page)}
	client := &http.Client{Transport: ogTitleRoundTripper(func(*http.Request) (*http.Response, error) {
		return ogTitleResponse(http.StatusOK, body), nil
	})}

	assert.Equal(t, "Early", importer.FetchOGTitle(context.Background(), client, "https://example.test/cutoff"))
	assert.Equal(t, int64(maxBytes), body.bytesRead.Load())
	assert.True(t, body.closed.Load())
}

func TestFetchOGTitleEnforces200UnicodeCharacterLimit(t *testing.T) {
	t.Parallel()

	t.Run("accepts 200 runes after entity decode and trim", func(t *testing.T) {
		t.Parallel()
		want := strings.Repeat("界", 200)
		content := " " + strings.Repeat("界", 199) + "&#x754C; "
		client := clientReturning(http.StatusOK, []byte(`<meta property="og:title" content="`+content+`">`))

		assert.Equal(t, want, importer.FetchOGTitle(context.Background(), client, "https://example.test/title-200"))
	})

	t.Run("rejects 201 runes instead of truncating", func(t *testing.T) {
		t.Parallel()
		content := strings.Repeat("界", 200) + "&#x754C;"
		client := clientReturning(http.StatusOK, []byte(`<meta property="og:title" content="`+content+`">`))

		assert.Empty(t, importer.FetchOGTitle(context.Background(), client, "https://example.test/title-201"))
	})
}

func TestFetchOGTitleFailureModes(t *testing.T) {
	t.Parallel()

	t.Run("nil client", func(t *testing.T) {
		t.Parallel()
		assert.NotPanics(t, func() {
			assert.Empty(t, importer.FetchOGTitle(context.Background(), nil, "https://example.test/page"))
		})
	})

	t.Run("invalid URL", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, importer.FetchOGTitle(context.Background(), http.DefaultClient, "://bad url"))
	})

	t.Run("transport error", func(t *testing.T) {
		t.Parallel()
		client := &http.Client{Transport: ogTitleRoundTripper(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline")
		})}
		assert.Empty(t, importer.FetchOGTitle(context.Background(), client, "https://example.test/page"))
	})

	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int64
		client := &http.Client{Transport: ogTitleRoundTripper(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return ogTitleResponse(http.StatusOK, io.NopCloser(strings.NewReader(`<meta property="og:title" content="wrong">`))), nil
		})}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.Empty(t, importer.FetchOGTitle(ctx, client, "https://example.test/page"))
		assert.Zero(t, calls.Load())
	})

	t.Run("non-200 closes without reading body", func(t *testing.T) {
		t.Parallel()
		body := &trackingReadCloser{Reader: strings.NewReader(`<meta property="og:title" content="wrong">`)}
		client := &http.Client{Transport: ogTitleRoundTripper(func(*http.Request) (*http.Response, error) {
			return ogTitleResponse(http.StatusNotFound, body), nil
		})}
		assert.Empty(t, importer.FetchOGTitle(context.Background(), client, "https://example.test/missing"))
		assert.Zero(t, body.bytesRead.Load())
		assert.True(t, body.closed.Load())
	})

	t.Run("body read error closes body", func(t *testing.T) {
		t.Parallel()
		body := &trackingReadCloser{Reader: errorReader{}}
		client := &http.Client{Transport: ogTitleRoundTripper(func(*http.Request) (*http.Response, error) {
			return ogTitleResponse(http.StatusOK, body), nil
		})}
		assert.Empty(t, importer.FetchOGTitle(context.Background(), client, "https://example.test/broken"))
		assert.True(t, body.closed.Load())
	})

	t.Run("invalid UTF-8 title", func(t *testing.T) {
		t.Parallel()
		body := append([]byte(`<meta property="og:title" content="`), 0xff)
		body = append(body, []byte(`">`)...)
		client := clientReturning(http.StatusOK, body)
		assert.Empty(t, importer.FetchOGTitle(context.Background(), client, "https://example.test/invalid"))
	})

	t.Run("NUL title", func(t *testing.T) {
		t.Parallel()
		body := []byte("<meta property=\"og:title\" content=\"unsafe\x00title\">")
		client := clientReturning(http.StatusOK, body)
		assert.Empty(t, importer.FetchOGTitle(context.Background(), client, "https://example.test/nul"))
	})
}

type ogTitleRoundTripper func(*http.Request) (*http.Response, error)

func (f ogTitleRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type trackingReadCloser struct {
	Reader    io.Reader
	bytesRead atomic.Int64
	closed    atomic.Bool
}

func (r *trackingReadCloser) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytesRead.Add(int64(n))
	return n, err
}

func (r *trackingReadCloser) Close() error {
	r.closed.Store(true)
	return nil
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func clientReturning(status int, body []byte) *http.Client {
	return &http.Client{Transport: ogTitleRoundTripper(func(*http.Request) (*http.Response, error) {
		return ogTitleResponse(status, io.NopCloser(bytes.NewReader(body))), nil
	})}
}

func ogTitleResponse(status int, body io.ReadCloser) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       body,
	}
}
