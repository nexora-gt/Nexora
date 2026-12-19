package ratelimit

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresLimiter is a fixed-window per-minute limiter stored in PostgreSQL so
// multiple Nexora processes share the same buckets.
type PostgresLimiter struct {
	db          *pgxpool.Pool
	perMinute   int
	mu          sync.Mutex
	lastCleanup time.Time
}

func NewPostgres(db *pgxpool.Pool, perMinute int) *PostgresLimiter {
	return &PostgresLimiter{db: db, perMinute: perMinute, lastCleanup: time.Now()}
}

func (l *PostgresLimiter) Allow(ctx context.Context, key string) bool {
	if l == nil || l.perMinute <= 0 || l.db == nil {
		return true
	}
	var count int
	err := l.db.QueryRow(ctx, `
		INSERT INTO rate_limit_buckets (bucket_key, window_start, count)
		VALUES ($1, date_trunc('minute', now()), 1)
		ON CONFLICT (bucket_key, window_start)
		DO UPDATE SET count = rate_limit_buckets.count + 1
		RETURNING count`, key).Scan(&count)
	if err != nil {
		// Fail open so a transient limiter database error does not take down the API.
		return true
	}
	l.maybeCleanup(ctx)
	return count <= l.perMinute
}

func (l *PostgresLimiter) RetryAfter(ctx context.Context, key string) time.Duration {
	now := time.Now()
	next := now.Truncate(time.Minute).Add(time.Minute)
	wait := next.Sub(now)
	if wait < time.Second {
		wait = time.Second
	}
	return wait
}

func (l *PostgresLimiter) maybeCleanup(ctx context.Context) {
	l.mu.Lock()
	if time.Since(l.lastCleanup) < 5*time.Minute {
		l.mu.Unlock()
		return
	}
	l.lastCleanup = time.Now()
	l.mu.Unlock()
	_, _ = l.db.Exec(ctx, `DELETE FROM rate_limit_buckets WHERE window_start < now() - interval '10 minutes'`)
}
