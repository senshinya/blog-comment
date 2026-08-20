package ratelimit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestLimiter_AllowAndRefill(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewWithClock(3, time.Minute, func() time.Time { return now })

	for i := 0; i < 3; i++ {
		ok, _ := l.Allow("a")
		assert.True(t, ok, "第 %d 次应放行", i+1)
	}
	ok, wait := l.Allow("a")
	assert.False(t, ok)
	assert.InDelta(t, 20, wait.Seconds(), 0.01, "3 次/分钟 → 补一个令牌要 20 秒")

	ok, _ = l.Allow("b")
	assert.True(t, ok, "不同 key 互不影响")

	now = now.Add(20 * time.Second)
	ok, _ = l.Allow("a")
	assert.True(t, ok, "20 秒后补回一个令牌")
	ok, _ = l.Allow("a")
	assert.False(t, ok)

	now = now.Add(10 * time.Minute)
	for i := 0; i < 3; i++ {
		ok, _ := l.Allow("a")
		assert.True(t, ok, "长时间后桶满，最多 3 个，不会超发")
	}
	ok, _ = l.Allow("a")
	assert.False(t, ok)
}

func TestLimiter_SweepsIdleBuckets(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewWithClock(1, time.Minute, func() time.Time { return now })
	l.Allow("idle")
	now = now.Add(2 * time.Minute)
	l.Allow("active")
	assert.NotContains(t, l.buckets, "idle")
	assert.Contains(t, l.buckets, "active")
}
