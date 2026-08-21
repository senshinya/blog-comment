// Package importer 把 giscus 使用的 GitHub Discussions 导入本服务（设计文档 §9）。
package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxGraphQLResponseBytes = 16 << 20

	// GraphQL errors 来自远端，逐层限幅以避免把响应放大到日志。
	maxGraphQLErrorCount        = 8
	maxGraphQLErrorMessageBytes = 256
	maxGraphQLErrorTextBytes    = 2048

	graphQLErrorTruncatedMessage = "… [truncated]"
)

// GraphQLClient 用 net/http 直接调 GitHub GraphQL，不引客户端库。
type GraphQLClient struct {
	Endpoint string
	Token    string
	HTTP     *http.Client
}

type gqlRequest struct {
	Query         string         `json:"query"`
	Variables     map[string]any `json:"variables,omitempty"`
	OperationName string         `json:"operationName,omitempty"`
}

type gqlError struct {
	Message string `json:"message"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

// Do 发送一个查询并把 data 解码进 out。HTTP 非 200 或返回 errors 都视为失败。
func (c *GraphQLClient) Do(ctx context.Context, operation, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(gqlRequest{Query: query, Variables: vars, OperationName: operation})
	if err != nil {
		return fmt.Errorf("GraphQL %s: 编码请求: %w", operation, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("GraphQL %s: 构造请求: %w", operation, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GraphQL %s: %w", operation, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphQLResponseBytes+1))
	if err != nil {
		return fmt.Errorf("GraphQL %s: 读响应: %w", operation, err)
	}
	tooLarge := len(raw) > maxGraphQLResponseBytes
	if tooLarge {
		raw = raw[:maxGraphQLResponseBytes]
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GraphQL %s: HTTP %d: %s", operation, resp.StatusCode, truncateUTF8(string(raw), 200))
	}
	if tooLarge {
		return fmt.Errorf("GraphQL %s: 响应超过 16 MiB 限制", operation)
	}

	var gr gqlResponse
	if err := json.Unmarshal(raw, &gr); err != nil {
		return fmt.Errorf("GraphQL %s: 解析响应: %w", operation, err)
	}
	if len(gr.Errors) > 0 {
		return newGraphQLError(operation, gr.Errors)
	}
	if out == nil {
		return nil
	}
	if len(gr.Data) == 0 || string(gr.Data) == "null" {
		return errors.New("GraphQL " + operation + ": 响应没有 data")
	}
	if err := json.Unmarshal(gr.Data, out); err != nil {
		return fmt.Errorf("GraphQL %s: 解码 data: %w", operation, err)
	}
	return nil
}

func truncateUTF8(s string, maxBytes int) string {
	return truncateUTF8WithMarker(s, maxBytes, "…")
}

func truncateUTF8WithMarker(s string, maxBytes int, marker string) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= maxBytes {
		return s
	}
	marker = strings.ToValidUTF8(marker, "�")
	if len(marker) > maxBytes {
		return utf8Prefix(marker, maxBytes)
	}
	return utf8Prefix(s, maxBytes-len(marker)) + marker
}

func utf8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.ValidString(s[:maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes]
}

func newGraphQLError(operation string, gqlErrors []gqlError) error {
	count := min(len(gqlErrors), maxGraphQLErrorCount)
	messages := make([]string, 0, count+1)
	for _, gqlErr := range gqlErrors[:count] {
		message := sanitizeLogText(gqlErr.Message)
		messages = append(messages, truncateUTF8(message, maxGraphQLErrorMessageBytes))
	}
	if omitted := len(gqlErrors) - count; omitted > 0 {
		messages = append(messages, fmt.Sprintf("… [%d more GraphQL errors]", omitted))
	}
	text := fmt.Sprintf("GraphQL %s: %s", sanitizeLogText(operation), strings.Join(messages, "; "))
	return errors.New(truncateUTF8WithMarker(text, maxGraphQLErrorTextBytes, graphQLErrorTruncatedMessage))
}

func sanitizeLogText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	var sanitized strings.Builder
	sanitized.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			r = ' '
		}
		sanitized.WriteRune(r)
	}
	return sanitized.String()
}

// pageInfo 是所有分页连接共用的游标信息。
//
//nolint:unused // Task 13 的 GraphQL 分页连接会共用这个投影。
type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}
