package httpapi

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"nexora.dev/nexora/internal/ratelimit"
)

type requestLimiter interface {
	Allow(ctx context.Context, key string) bool
	RetryAfter(ctx context.Context, key string) time.Duration
}

type memoryLimiterAdapter struct {
	inner *ratelimit.Limiter
}

func (m memoryLimiterAdapter) Allow(_ context.Context, key string) bool {
	return m.inner.Allow(key, time.Now())
}

func (m memoryLimiterAdapter) RetryAfter(_ context.Context, key string) time.Duration {
	return m.inner.RetryAfter(key, time.Now())
}

func newRequestLimiter(backend string, pool *pgxpool.Pool, perMinute int) requestLimiter {
	if backend == "postgres" {
		return ratelimit.NewPostgres(pool, perMinute)
	}
	return memoryLimiterAdapter{inner: ratelimit.New(perMinute)}
}
