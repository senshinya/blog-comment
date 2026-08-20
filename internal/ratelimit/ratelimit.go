// Package ratelimit 提供按 key 的进程内令牌桶限速。单实例部署下足够。
package ratelimit

import (
	"sync"
	"time"
)

type Limiter struct {
	mu      sync.Mutex
	limit   float64
	refill  float64 // 每秒补充的令牌数
	window  time.Duration
	now     func() time.Time
	buckets map[string]*bucket
	swept   time.Time
}

type bucket struct {
	tokens  float64
	updated time.Time
}

// New 创建限速器：每 window 内每个 key 最多 limit 次。
func New(limit int, window time.Duration) *Limiter {
	return NewWithClock(limit, window, time.Now)
}

// NewWithClock 同 New，但时钟可注入，便于写不依赖墙上时间的测试。
func NewWithClock(limit int, window time.Duration, now func() time.Time) *Limiter {
	return &Limiter{
		limit:   float64(limit),
		refill:  float64(limit) / window.Seconds(),
		window:  window,
		now:     now,
		buckets: map[string]*bucket{},
		swept:   now(),
	}
}

// Allow 消耗一个令牌；不够时返回 false 与建议等待时长。
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	l.sweep(now)

	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.limit, updated: now}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.updated).Seconds()
	b.tokens = min(l.limit, b.tokens+elapsed*l.refill)
	b.updated = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) / l.refill * float64(time.Second))
	return false, wait
}

// sweep 每个 window 清理一次长期不活跃的桶，避免 map 无限增长。
func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < l.window {
		return
	}
	for k, b := range l.buckets {
		if now.Sub(b.updated) >= l.window {
			delete(l.buckets, k)
		}
	}
	l.swept = now
}
