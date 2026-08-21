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
	"unicode/utf8"
)

const maxGraphQLResponseBytes = 16 << 20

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

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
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
		messages := make([]string, len(gr.Errors))
		for i, gqlErr := range gr.Errors {
			messages[i] = gqlErr.Message
		}
		return fmt.Errorf("GraphQL %s: %s", operation, strings.Join(messages, "; "))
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
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= maxBytes {
		return s
	}
	for maxBytes > 0 && !utf8.ValidString(s[:maxBytes]) {
		maxBytes--
	}
	return s[:maxBytes] + "…"
}

// pageInfo 是所有分页连接共用的游标信息。
//
//nolint:unused // Task 13 的 GraphQL 分页连接会共用这个投影。
type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}
