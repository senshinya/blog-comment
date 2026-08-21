package importer

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultGitHubGraphQLURL = "https://api.github.com/graphql"
	graphQLHTTPTimeout      = 60 * time.Second
)

func ValidateGraphQLEndpoint(raw string) (string, error) {
	endpoint, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(raw) != raw || endpoint.Opaque != "" ||
		!endpoint.IsAbs() || endpoint.Host == "" || endpoint.Hostname() == "" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery ||
		endpoint.Fragment != "" || strings.Contains(raw, "#") || strings.HasSuffix(endpoint.Host, ":") {
		return "", errors.New("GITHUB_GRAPHQL_URL 必须是无凭据、查询和片段的绝对 URL")
	}
	if port := endpoint.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("GITHUB_GRAPHQL_URL 包含无效端口")
		}
	}

	switch strings.ToLower(endpoint.Scheme) {
	case "https":
		return raw, nil
	case "http":
		hostname := strings.ToLower(endpoint.Hostname())
		if hostname == "localhost" {
			return raw, nil
		}
		ip := net.ParseIP(hostname)
		if ip != nil && ip.IsLoopback() {
			return raw, nil
		}
	}
	return "", errors.New("GITHUB_GRAPHQL_URL 必须使用 HTTPS（仅 localhost 或回环 IP 可使用 HTTP）")
}

func NewGraphQLHTTPClient() *http.Client {
	return &http.Client{
		Timeout: graphQLHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
