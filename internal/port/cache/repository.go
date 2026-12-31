package cache

import (
	"context"
	"time"
)

//go:generate mockgen -source=repository.go -destination=mocks/mock_cache.go -package=mocks
type Cache interface {
	Set(ctx context.Context, key string, value string, expire time.Duration) error
	Get(ctx context.Context, key string) (string, error)
}

type RateLimiter interface {
	// RunScript takes one token from the bucket at key. rate is tokens per second.
	RunScript(ctx context.Context, key string, capacity int, rate float64, now int64) (any, error)
}
