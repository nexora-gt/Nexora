package ratelimit

import (
	"testing"
	"time"
)

func TestLimiterBurstAndRefill(t *testing.T) {
	limiter := New(2) // 2 per minute, burst 2
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	if !limiter.Allow("ip", now) || !limiter.Allow("ip", now) {
		t.Fatal("burst requests should be allowed")
	}
	if limiter.Allow("ip", now) {
		t.Fatal("third immediate request should be denied")
	}
	if !limiter.Allow("other", now) {
		t.Fatal("unrelated key should have its own bucket")
	}
}

func TestLimiterRefillAndDisabled(t *testing.T) {
	limiter := New(60) // 1 token per second, burst 60
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 60; i++ {
		if !limiter.Allow("ip", now) {
			t.Fatalf("request %d should be allowed", i)
		}
	}
	if limiter.Allow("ip", now) {
		t.Fatal("request over burst should be denied")
	}
	if !limiter.Allow("ip", now.Add(time.Second)) {
		t.Fatal("request after refill should be allowed")
	}
	if retry := limiter.RetryAfter("ip", now); retry <= 0 || retry > time.Minute {
		t.Fatalf("RetryAfter = %v", retry)
	}

	disabled := New(0)
	for i := 0; i < 1000; i++ {
		if !disabled.Allow("ip", now) {
			t.Fatal("disabled limiter must allow everything")
		}
	}
}
