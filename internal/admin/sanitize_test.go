package admin_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/senshinya/blog-comment/internal/admin"
)

func TestClassifyDeliveryErrorReturnsOnlyStableSafeClasses(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  *string
		want string
	}{
		{name: "nil", want: ""},
		{name: "empty", raw: stringPtr(""), want: ""},
		{name: "timeout is case insensitive and takes priority", raw: stringPtr("535 AUTH connection failure: I/O TiMeOuT for private@example.com"), want: "timeout"},
		{name: "authentication before connection", raw: stringPtr("SMTP 535 Authentication failed after connection; password=secret"), want: "authentication_failed"},
		{name: "connection", raw: stringPtr("dial tcp db.internal:25: CONNECTION REFUSED; dsn=postgres://user:pass@db/private"), want: "connection_failed"},
		{name: "delivery fallback", raw: stringPtr("550 mailbox unavailable for private@example.com\r\nSMTP server text password=secret DSN=postgres://user:pass@db/private"), want: "delivery_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := admin.ClassifyDeliveryError(tc.raw)
			assert.Equal(t, tc.want, got)
			if tc.raw != nil {
				if *tc.raw != "" {
					assert.NotEqual(t, *tc.raw, got)
				}
				assert.NotContains(t, got, "private@example.com")
				assert.NotContains(t, got, "password=secret")
				assert.NotContains(t, got, "postgres://")
				assert.NotContains(t, got, "\r")
				assert.NotContains(t, got, "\n")
			}
			assert.Contains(t, []string{"", "timeout", "authentication_failed", "connection_failed", "delivery_failed"}, got)
		})
	}
}

func stringPtr(value string) *string { return &value }
