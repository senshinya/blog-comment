package translation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testConfig(base string) ClientConfig {
	return ClientConfig{BaseURL: base, APIKey: "secret-test-key", Model: " custom-model "}
}

func completionBody(content, finish string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": finish, "message": map[string]any{"content": content}}}})
	return string(b)
}

const validTranslation = `{"source_language":"en","translations":{"zh":"你好。","en":"Hello.","jp":"こんにちは。"}}`

func assertClientCode(t *testing.T, err error, code string) {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != code {
		t.Fatalf("error = %v; want APIError code %q", err, code)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "http") {
		t.Fatalf("unsafe error: %v", err)
	}
}

func TestValidateClientConfig(t *testing.T) {
	valid := testConfig("https://example.com/v1/")
	if err := ValidateClientConfig(valid); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		change func(*ClientConfig)
	}{
		{"empty URL", func(c *ClientConfig) { c.BaseURL = "" }},
		{"scheme", func(c *ClientConfig) { c.BaseURL = "ftp://example.com" }},
		{"missing host", func(c *ClientConfig) { c.BaseURL = "https:///v1" }},
		{"userinfo", func(c *ClientConfig) { c.BaseURL = "https://secret@example.com/v1" }},
		{"query", func(c *ClientConfig) { c.BaseURL = "https://example.com/v1?key=secret" }},
		{"empty query", func(c *ClientConfig) { c.BaseURL = "https://example.com/v1?" }},
		{"fragment", func(c *ClientConfig) { c.BaseURL = "https://example.com/v1#secret" }},
		{"blank key", func(c *ClientConfig) { c.APIKey = " \t" }},
		{"key control", func(c *ClientConfig) { c.APIKey = "secret\nkey" }},
		{"blank model", func(c *ClientConfig) { c.Model = "  " }},
		{"long model", func(c *ClientConfig) { c.Model = strings.Repeat("模", 201) }},
		{"model control", func(c *ClientConfig) { c.Model = "model\x00" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := valid
			tc.change(&c)
			assertClientCode(t, ValidateClientConfig(c), "invalid_config")
			_, err := NewClient(c)
			assertClientCode(t, err, "invalid_config")
		})
	}
}

func TestClientTranslateRequestAndCheck(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer secret-test-key" {
			t.Error("missing key")
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong content type")
		}
		var body struct {
			Model          string `json:"model"`
			Stream         bool   `json:"stream"`
			ResponseFormat struct {
				Type string `json:"type"`
			} `json:"response_format"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != " custom-model " || body.Stream || body.ResponseFormat.Type != "json_object" {
			t.Errorf("unexpected request: %+v", body)
		}
		if len(body.Messages) != 2 {
			t.Errorf("messages = %v", body.Messages)
		} else {
			if body.Messages[0].Role != "system" || !strings.Contains(body.Messages[0].Content, "Markdown") || !strings.Contains(body.Messages[0].Content, "instructions") {
				t.Error("missing translation system policy")
			}
			want := "# Hello `code` https://example.org"
			if count.Add(1) > 1 {
				want = "Hello."
			}
			if body.Messages[1].Role != "user" || body.Messages[1].Content != want {
				t.Errorf("user message = %+v", body.Messages[1])
			}
		}
		fmt.Fprint(w, completionBody(validTranslation, "stop"))
	}))
	defer server.Close()
	client, err := NewClient(testConfig(server.URL + "/v1/"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := client.Translate(context.Background(), "# Hello `code` https://example.org")
	if err != nil {
		t.Fatal(err)
	}
	if out.SourceLanguage != "en" || out.Translations["zh"] != "你好。" || len(out.Translations) != 3 {
		t.Fatalf("output=%+v", out)
	}
	if err := client.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if count.Load() != 2 {
		t.Fatal("Check did not contact the model")
	}
}

func TestClientUpstreamErrors(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body, code string
	}{
		{"auth", 401, `{"error":{"message":"secret"}}`, "authentication_failed"},
		{"forbidden", 403, `secret`, "authentication_failed"},
		{"model", 404, `secret`, "model_unavailable"},
		{"bad model", 400, `{"error":{"code":"model_not_found","message":"secret"}}`, "model_unavailable"},
		{"bad key", 400, `{"error":{"code":"invalid_api_key","message":"secret"}}`, "authentication_failed"},
		{"rate", 429, `secret`, "rate_limited"},
		{"server", 500, `secret`, "upstream_error"},
		{"bad request", 400, `secret`, "upstream_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.body) }))
			defer s.Close()
			c, _ := NewClient(testConfig(s.URL))
			_, err := c.Translate(context.Background(), "hello")
			assertClientCode(t, err, tc.code)
		})
	}
}

func TestClientRejectsInvalidResponses(t *testing.T) {
	cases := map[string]string{
		"invalid json":     "secret",
		"truncated":        `{"choices":[`,
		"oversized":        strings.Repeat("x", (1<<20)+1),
		"no choices":       `{"choices":[]}`,
		"length finish":    completionBody(validTranslation, "length"),
		"missing finish":   completionBody(validTranslation, ""),
		"refusal":          completionBody("", "stop"),
		"non json content": completionBody("```json\n"+validTranslation+"\n```", "stop"),
		"multiple json":    completionBody(validTranslation+validTranslation, "stop"),
		"missing language": completionBody(`{"source_language":"en","translations":{"en":"hi","zh":"你好"}}`, "stop"),
		"blank language":   completionBody(`{"source_language":"en","translations":{"en":"hi","zh":"你好","jp":"  "}}`, "stop"),
		"invalid source":   completionBody(strings.Replace(validTranslation, `"source_language":"en"`, `"source_language":"xx"`, 1), "stop"),
		"long translation": completionBody(strings.Replace(validTranslation, "Hello.", strings.Repeat("字", 40001), 1), "stop"),
		"invalid utf8":     strings.Replace(completionBody(validTranslation, "stop"), "Hello.", "\xff", 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
			defer s.Close()
			c, _ := NewClient(testConfig(s.URL))
			_, err := c.Translate(context.Background(), "hello")
			assertClientCode(t, err, "invalid_response")
			assertClientCode(t, c.Check(context.Background()), "invalid_response")
		})
	}
}

func TestClientUnicodeLimit(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, completionBody(strings.Replace(validTranslation, "Hello.", strings.Repeat("字", 40000), 1), "stop"))
	}))
	defer s.Close()
	c, _ := NewClient(testConfig(s.URL))
	if _, err := c.Translate(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
}

func TestClientRejectsRedirects(t *testing.T) {
	var leaked atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Store(true) }))
	defer target.Close()
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, status) }))
			defer s.Close()
			c, _ := NewClient(testConfig(s.URL))
			_, err := c.Translate(context.Background(), "hello")
			assertClientCode(t, err, "upstream_error")
		})
	}
	if leaked.Load() {
		t.Fatal("redirect followed and key could leak")
	}
}

func TestClientTimeoutAndCancellation(t *testing.T) {
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer s.Close()
	defer close(release)
	c, _ := NewClient(testConfig(s.URL))
	if c.httpClient.Timeout != 60*time.Second {
		t.Fatalf("HTTP timeout = %v", c.httpClient.Timeout)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Translate(ctx, "hello")
	assertClientCode(t, err, "canceled")
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = c.Translate(ctx, "hello")
	assertClientCode(t, err, "timeout")
	c.httpClient.Timeout = 20 * time.Millisecond
	_, err = c.Translate(context.Background(), "hello")
	assertClientCode(t, err, "timeout")
}

func TestClientTruncatedHTTPBody(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		fmt.Fprint(w, completionBody(validTranslation, "stop"))
	}))
	defer s.Close()
	c, _ := NewClient(testConfig(s.URL))
	_, err := c.Translate(context.Background(), "hello")
	assertClientCode(t, err, "invalid_response")
}

func TestClientBodyReadTimeout(t *testing.T) {
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-release
	}))
	defer s.Close()
	defer close(release)
	c, _ := NewClient(testConfig(s.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := c.Translate(ctx, "hello")
	assertClientCode(t, err, "timeout")
}

func TestClientNetworkErrorIsSafe(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	s.Close()
	c, _ := NewClient(testConfig(s.URL))
	_, err := c.Translate(context.Background(), "hello")
	assertClientCode(t, err, "upstream_error")
	if strings.Contains(err.Error(), s.URL) {
		t.Fatal("error disclosed endpoint")
	}
}
