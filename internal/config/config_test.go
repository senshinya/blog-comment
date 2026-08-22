package config

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validEnv() map[string]string {
	return map[string]string{
		"DATABASE_URL":         "postgres://u:p@localhost:5432/db",
		"SESSION_SECRET":       "0123456789abcdef0123456789abcdef",
		"GITHUB_CLIENT_ID":     "id",
		"GITHUB_CLIENT_SECRET": "secret",
		"SITE_ORIGIN":          "https://blog.example.com",
		"PUBLIC_URL":           "https://comment.example.com/",
		"OWNER_GITHUB_ID":      "12345",
		"SMTP_HOST":            "smtp.example.com",
		"SMTP_PORT":            "587",
		"SMTP_USERNAME":        "user",
		"SMTP_PASSWORD":        "pass",
		"SMTP_FROM":            "Blog <noreply@example.com>",
	}
}

func lookupFrom(m map[string]string) Lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoad_ValidWithDefaults(t *testing.T) {
	cfg, err := Load(lookupFrom(validEnv()))
	require.NoError(t, err)
	assert.Equal(t, "https://github.com", cfg.GitHubBaseURL)
	assert.Equal(t, "https://api.github.com", cfg.GitHubAPIBaseURL)
	assert.Empty(t, cfg.GitHubToken)
	assert.Equal(t, "https://api.github.com/graphql", cfg.GitHubGraphQLURL)
	assert.Equal(t, "https://comment.example.com", cfg.PublicURL, "末尾斜杠应被去掉")
	assert.Equal(t, int64(12345), cfg.OwnerGitHubID)
	assert.Equal(t, 587, cfg.SMTP.Port)
	assert.True(t, cfg.CookieSecure)
	assert.Equal(t, http.SameSiteLaxMode, cfg.CookieSameSite)
	assert.Empty(t, cfg.TrustedSiteOrigins)
	assert.Equal(t, []string{"https://blog.example.com"}, cfg.SiteOrigins())
	assert.Equal(t, "production", cfg.Env)
	assert.False(t, cfg.Development())
	assert.Equal(t, ":8080", cfg.ListenAddr)
	assert.True(t, cfg.AutoMigrate)
	assert.Equal(t, slog.LevelInfo, cfg.LogLevel)
	assert.Equal(t, []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}, cfg.TrustedProxies)
	assert.Empty(t, cfg.OwnerEmail)
}

func TestLoad_TrustedSiteOriginsAreNormalizedAndDeduplicated(t *testing.T) {
	env := validEnv()
	env["TRUSTED_SITE_ORIGINS"] = " http://localhost:3000,https://preview.example.com:443,http://localhost:3000,https://blog.example.com "
	cfg, err := Load(lookupFrom(env))
	require.NoError(t, err)
	assert.Equal(t, []string{"http://localhost:3000", "https://preview.example.com"}, cfg.TrustedSiteOrigins)
	assert.Equal(t, []string{"https://blog.example.com", "http://localhost:3000", "https://preview.example.com"}, cfg.SiteOrigins())

	got := cfg.SiteOrigins()
	got[0] = "mutated"
	assert.Equal(t, "https://blog.example.com", cfg.SiteOrigins()[0], "调用方不能修改配置内部 slice")
}

func TestLoad_TrustedSiteOriginsCanonicalizePorts(t *testing.T) {
	env := validEnv()
	env["TRUSTED_SITE_ORIGINS"] = "http://localhost:03000,http://legacy.example:080,https://secure.example:0443"
	cfg, err := Load(lookupFrom(env))
	require.NoError(t, err)
	assert.Equal(t, []string{"http://localhost:3000", "http://legacy.example", "https://secure.example"}, cfg.TrustedSiteOrigins)
}

func TestLoad_RejectsInvalidTrustedSiteOrigins(t *testing.T) {
	for _, value := range []string{
		",",
		"https://preview.example.com/",
		"https://preview.example.com/path",
		"https://preview.example.com?x=1",
		"https://preview.example.com#fragment",
		"https://user@preview.example.com",
		"https://*.example.com",
		"https://preview.example.com:",
		"https://preview.example.com:65536",
		"file://preview.example.com",
	} {
		t.Run(value, func(t *testing.T) {
			env := validEnv()
			env["TRUSTED_SITE_ORIGINS"] = value
			_, err := Load(lookupFrom(env))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "TRUSTED_SITE_ORIGINS")
		})
	}
}

func TestLoad_CookieSameSite(t *testing.T) {
	env := validEnv()
	env["COOKIE_SAME_SITE"] = "none"
	cfg, err := Load(lookupFrom(env))
	require.NoError(t, err)
	assert.Equal(t, http.SameSiteNoneMode, cfg.CookieSameSite)

	env["COOKIE_SAME_SITE"] = "strict"
	cfg, err = Load(lookupFrom(env))
	require.NoError(t, err)
	assert.Equal(t, http.SameSiteStrictMode, cfg.CookieSameSite)

	env["COOKIE_SAME_SITE"] = "none"
	env["COOKIE_SECURE"] = "false"
	_, err = Load(lookupFrom(env))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "COOKIE_SAME_SITE=none")

	env["COOKIE_SAME_SITE"] = "invalid"
	env["COOKIE_SECURE"] = "true"
	_, err = Load(lookupFrom(env))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "COOKIE_SAME_SITE")
}

func TestLoad_GitHubTokenIsOptionalAndPreservesRawBytes(t *testing.T) {
	cfg, err := Load(lookupFrom(validEnv()))
	require.NoError(t, err)
	assert.Empty(t, cfg.GitHubToken)

	env := validEnv()
	const token = "github_pat_RAW-value_123"
	env["GITHUB_TOKEN"] = token
	cfg, err = Load(lookupFrom(env))
	require.NoError(t, err)
	assert.Equal(t, token, cfg.GitHubToken)
}

func TestLoad_GitHubTokenRejectsUnicodeWhitespaceAndControlWithoutEcho(t *testing.T) {
	for _, token := range []string{
		"github-secret token",
		"github-secret\u2003token",
		"github-secret\ntoken",
		"github-secret\x00token",
	} {
		t.Run(strings.ReplaceAll(token, "github-secret", "secret"), func(t *testing.T) {
			env := validEnv()
			env["GITHUB_TOKEN"] = token
			_, err := Load(lookupFrom(env))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "GITHUB_TOKEN")
			assert.NotContains(t, err.Error(), "github-secret")
		})
	}
}

func TestLoad_GraphQLEndpointUsesSharedValidationWithoutEcho(t *testing.T) {
	env := validEnv()
	env["GITHUB_GRAPHQL_URL"] = "https://github.example/graphql"
	cfg, err := Load(lookupFrom(env))
	require.NoError(t, err)
	assert.Equal(t, env["GITHUB_GRAPHQL_URL"], cfg.GitHubGraphQLURL)

	for _, endpoint := range []string{
		"http://github.example/graphql",
		" https://github.example/graphql",
		"https://user:endpoint-secret@github.example/graphql",
		"https://github.example/graphql?token=endpoint-secret",
	} {
		env["GITHUB_GRAPHQL_URL"] = endpoint
		_, err = Load(lookupFrom(env))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GITHUB_GRAPHQL_URL")
		assert.NotContains(t, err.Error(), "endpoint-secret")
	}
}

func TestLoad_Overrides(t *testing.T) {
	env := validEnv()
	env["COOKIE_SECURE"] = "false"
	env["ENV"] = "development"
	env["LOG_LEVEL"] = "debug"
	env["TRUSTED_PROXIES"] = "10.1.0.0/16, 192.168.1.1/32"
	env["OWNER_EMAIL"] = "me@example.com"
	cfg, err := Load(lookupFrom(env))
	require.NoError(t, err)
	assert.False(t, cfg.CookieSecure)
	assert.True(t, cfg.Development())
	assert.Equal(t, slog.LevelDebug, cfg.LogLevel)
	assert.Equal(t, []string{"10.1.0.0/16", "192.168.1.1/32"}, cfg.TrustedProxies)
	assert.Equal(t, "me@example.com", cfg.OwnerEmail)
}

func TestLoad_TrustedProxies(t *testing.T) {
	env := validEnv()
	env["TRUSTED_PROXIES"] = "10.0.0.0/8, 192.168.1.1"
	cfg, err := Load(lookupFrom(env))
	require.NoError(t, err)
	assert.Equal(t, []string{"10.0.0.0/8", "192.168.1.1"}, cfg.TrustedProxies, "CIDR 与裸 IP 都接受")

	env["TRUSTED_PROXIES"] = "10.0.0.0/8x"
	_, err = Load(lookupFrom(env))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TRUSTED_PROXIES")

	env["TRUSTED_PROXIES"] = ","
	_, err = Load(lookupFrom(env))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TRUSTED_PROXIES")
}

func TestLoad_ReportsAllProblems(t *testing.T) {
	env := validEnv()
	delete(env, "DATABASE_URL")
	delete(env, "SMTP_HOST")
	env["SESSION_SECRET"] = "short"
	env["ENV"] = "staging"
	env["SITE_ORIGIN"] = "https://blog.example.com/path"
	env["OWNER_GITHUB_ID"] = "abc"
	_, err := Load(lookupFrom(env))
	require.Error(t, err)
	msg := err.Error()
	for _, want := range []string{"DATABASE_URL", "SMTP_HOST", "SESSION_SECRET", "ENV", "SITE_ORIGIN", "OWNER_GITHUB_ID"} {
		assert.Contains(t, msg, want)
	}
}
