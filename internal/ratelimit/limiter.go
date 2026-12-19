package ratelimit

import (
	"math"
	"sync"
	"time"
)

// Limiter is a small in-memory token bucket keyed by client identity.
type Limiter struct {
	mu          sync.Mutex
	perMinute   float64
	burst       float64
	buckets     map[string]*bucket
	lastCleanup time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// New creates a limiter allowing perMinute requests per key with a burst equal
// to perMinute. A non-positive perMinute disables limiting.
func New(perMinute int) *Limiter {
	if perMinute <= 0 {
		return &Limiter{}
	}
	return &Limiter{
		perMinute:   float64(perMinute),
		burst:       float64(perMinute),
		buckets:     make(map[string]*bucket),
		lastCleanup: time.Now(),
	}
}

// Allow reports whether a request from key is allowed at now.
func (l *Limiter) Allow(key string, now time.Time) bool {
	if l == nil || l.perMinute <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.buckets == nil {
		l.buckets = make(map[string]*bucket)
	}
	if now.Sub(l.lastCleanup) > 5*time.Minute {
		l.cleanupLocked(now)
	}

	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(l.burst, b.tokens+elapsed*(l.perMinute/60.0))
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// RetryAfter estimates how long until the key has at least one token.
func (l *Limiter) RetryAfter(key string, now time.Time) time.Duration {
	if l == nil || l.perMinute <= 0 {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok || b.tokens >= 1 {
		return 0
	}
	missing := 1 - b.tokens
	seconds := missing / (l.perMinute / 60.0)
	return time.Duration(seconds * float64(time.Second))
}

func (l *Limiter) cleanupLocked(now time.Time) {
	l.lastCleanup = now
	for key, b := range l.buckets {
		elapsed := now.Sub(b.last).Seconds()
		if elapsed > 0 {
			b.tokens = math.Min(l.burst, b.tokens+elapsed*(l.perMinute/60.0))
		}
		if b.tokens >= l.burst {
			delete(l.buckets, key)
		}
	}
}
