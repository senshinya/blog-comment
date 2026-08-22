// Package config 从环境变量加载服务配置并一次性校验。
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/senshinya/blog-comment/internal/importer"
)

type SMTP struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
}

type Config struct {
	DatabaseURL        string
	SessionSecret      []byte
	GitHubClientID     string
	GitHubClientSecret string
	GitHubBaseURL      string
	GitHubAPIBaseURL   string
	GitHubToken        string
	GitHubGraphQLURL   string
	SiteOrigin         string
	TrustedSiteOrigins []string
	PublicURL          string
	OwnerGitHubID      int64
	OwnerEmail         string
	SMTP               SMTP
	CookieSecure       bool
	CookieSameSite     http.SameSite
	Env                string
	ListenAddr         string
	AutoMigrate        bool
	LogLevel           slog.Level
	TrustedProxies     []string
}

func (c *Config) Development() bool { return c.Env == "development" }

// SiteOrigins 返回普通站点 API 接受的全部精确 Origin，主站始终排在首位。
func (c *Config) SiteOrigins() []string {
	origins := make([]string, 0, 1+len(c.TrustedSiteOrigins))
	if c.SiteOrigin != "" {
		origins = append(origins, c.SiteOrigin)
	}
	return append(origins, c.TrustedSiteOrigins...)
}

// Lookup 抽象 os.LookupEnv，便于测试。
type Lookup func(key string) (string, bool)

func FromEnv() (*Config, error) { return Load(os.LookupEnv) }

var defaultTrustedProxies = []string{"127.0.0.1/32", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}

// Load 读取全部配置；任何问题都收集起来一次性返回。
func Load(lookup Lookup) (*Config, error) {
	var problems []string
	problem := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}
	require := func(key string) string {
		v := get(key)
		if v == "" {
			problem("%s 未设置", key)
		}
		return v
	}
	optional := func(key, def string) string {
		if v := get(key); v != "" {
			return v
		}
		return def
	}
	parseBool := func(key string, def bool) bool {
		v := get(key)
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			problem("%s 必须是 true/false", key)
			return def
		}
		return b
	}
	requireInt := func(key string) int {
		v := require(key)
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			problem("%s 必须是整数", key)
		}
		return n
	}
	requireOrigin := func(key string) string {
		v := require(key)
		if v == "" {
			return ""
		}
		origin, err := normalizeOrigin(v, true)
		if err != nil {
			problem("%s 必须是 http(s)://host 形式", key)
			return ""
		}
		return origin
	}

	cfg := &Config{}
	cfg.DatabaseURL = require("DATABASE_URL")

	secret := require("SESSION_SECRET")
	if secret != "" && len(secret) < 32 {
		problem("SESSION_SECRET 至少 32 字节")
	}
	cfg.SessionSecret = []byte(secret)

	cfg.GitHubClientID = require("GITHUB_CLIENT_ID")
	cfg.GitHubClientSecret = require("GITHUB_CLIENT_SECRET")
	cfg.GitHubBaseURL = strings.TrimRight(optional("GITHUB_BASE_URL", "https://github.com"), "/")
	cfg.GitHubAPIBaseURL = strings.TrimRight(optional("GITHUB_API_BASE_URL", "https://api.github.com"), "/")
	rawGitHubToken, _ := lookup("GITHUB_TOKEN")
	if rawGitHubToken != "" {
		if strings.IndexFunc(rawGitHubToken, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) >= 0 {
			problem("GITHUB_TOKEN 不能包含空白或控制字符")
		} else {
			cfg.GitHubToken = rawGitHubToken
		}
	}
	rawGraphQLURL, _ := lookup("GITHUB_GRAPHQL_URL")
	if rawGraphQLURL == "" {
		rawGraphQLURL = importer.DefaultGitHubGraphQLURL
	}
	if validated, err := importer.ValidateGraphQLEndpoint(rawGraphQLURL); err != nil {
		problem("%s", err.Error())
	} else {
		cfg.GitHubGraphQLURL = validated
	}

	cfg.SiteOrigin = requireOrigin("SITE_ORIGIN")
	cfg.PublicURL = requireOrigin("PUBLIC_URL")
	if raw := get("TRUSTED_SITE_ORIGINS"); raw != "" {
		seen := map[string]struct{}{cfg.SiteOrigin: {}}
		entries := 0
		for _, item := range strings.Split(raw, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			entries++
			origin, err := normalizeOrigin(item, false)
			if err != nil {
				problem("TRUSTED_SITE_ORIGINS: 无效的 Origin %q", item)
				continue
			}
			if _, ok := seen[origin]; ok {
				continue
			}
			seen[origin] = struct{}{}
			cfg.TrustedSiteOrigins = append(cfg.TrustedSiteOrigins, origin)
		}
		if entries == 0 {
			problem("TRUSTED_SITE_ORIGINS 已设置但没有有效条目")
		}
	}

	if v := require("OWNER_GITHUB_ID"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			problem("OWNER_GITHUB_ID 必须是正整数")
		}
		cfg.OwnerGitHubID = id
	}
	cfg.OwnerEmail = get("OWNER_EMAIL")

	cfg.SMTP.Host = require("SMTP_HOST")
	cfg.SMTP.Port = requireInt("SMTP_PORT")
	cfg.SMTP.Username = require("SMTP_USERNAME")
	cfg.SMTP.Password = require("SMTP_PASSWORD")
	cfg.SMTP.From = require("SMTP_FROM")

	cfg.CookieSecure = parseBool("COOKIE_SECURE", true)
	switch strings.ToLower(optional("COOKIE_SAME_SITE", "lax")) {
	case "lax":
		cfg.CookieSameSite = http.SameSiteLaxMode
	case "strict":
		cfg.CookieSameSite = http.SameSiteStrictMode
	case "none":
		cfg.CookieSameSite = http.SameSiteNoneMode
		if !cfg.CookieSecure {
			problem("COOKIE_SAME_SITE=none 要求 COOKIE_SECURE=true")
		}
	default:
		problem("COOKIE_SAME_SITE 只能是 lax/strict/none")
	}
	cfg.Env = optional("ENV", "production")
	if cfg.Env != "production" && cfg.Env != "development" {
		problem("ENV 只能是 production 或 development")
	}
	cfg.ListenAddr = optional("LISTEN_ADDR", ":8080")
	cfg.AutoMigrate = parseBool("AUTO_MIGRATE", true)

	switch strings.ToLower(optional("LOG_LEVEL", "info")) {
	case "debug":
		cfg.LogLevel = slog.LevelDebug
	case "info":
		cfg.LogLevel = slog.LevelInfo
	case "warn":
		cfg.LogLevel = slog.LevelWarn
	case "error":
		cfg.LogLevel = slog.LevelError
	default:
		problem("LOG_LEVEL 只能是 debug/info/warn/error")
	}

	if v := get("TRUSTED_PROXIES"); v != "" {
		entries := 0
		for _, p := range strings.Split(v, ",") {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			entries++
			if _, _, err := net.ParseCIDR(p); err != nil && net.ParseIP(p) == nil {
				problem("TRUSTED_PROXIES: 无效的 IP/CIDR %q", p)
				continue
			}
			cfg.TrustedProxies = append(cfg.TrustedProxies, p)
		}
		if entries == 0 {
			problem("TRUSTED_PROXIES 已设置但没有有效条目")
		}
	} else {
		cfg.TrustedProxies = append([]string(nil), defaultTrustedProxies...)
	}

	if len(problems) > 0 {
		return nil, fmt.Errorf("配置错误：\n  - %s", strings.Join(problems, "\n  - "))
	}
	return cfg, nil
}

func normalizeOrigin(raw string, allowRootPath bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("无效 Origin")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("无效 scheme")
	}
	if strings.Contains(u.Host, "*") || strings.ContainsAny(raw, "\\\r\n\t") {
		return "", fmt.Errorf("无效 host")
	}
	port := u.Port()
	if strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("无效 port")
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("无效 port")
		}
		port = strconv.Itoa(n)
		if (scheme == "http" && n == 80) || (scheme == "https" && n == 443) {
			port = ""
		}
	}
	if u.Path != "" && (!allowRootPath || u.Path != "/") {
		return "", fmt.Errorf("不能带 path")
	}
	if u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return "", fmt.Errorf("不能带 query 或 fragment")
	}
	hostname := strings.ToLower(u.Hostname())
	host := hostname
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	return scheme + "://" + host, nil
}
