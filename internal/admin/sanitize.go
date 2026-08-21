package admin

import "strings"

// ClassifyDeliveryError 把内部投递错误压缩为固定公开分类，绝不返回原文。
func ClassifyDeliveryError(raw *string) string {
	if raw == nil {
		return ""
	}
	value := strings.ToLower(strings.TrimSpace(*raw))
	if value == "" {
		return ""
	}
	switch {
	case strings.Contains(value, "deadline"), strings.Contains(value, "timeout"), strings.Contains(value, "timed out"):
		return "timeout"
	case strings.Contains(value, "auth"), strings.Contains(value, "535"):
		return "authentication_failed"
	case strings.Contains(value, "connect"), strings.Contains(value, "dial tcp"),
		strings.Contains(value, "network unreachable"), strings.Contains(value, "no route"):
		return "connection_failed"
	default:
		return "delivery_failed"
	}
}
