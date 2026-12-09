package cache

import (
	"context"
	"errors"
	"time"

	"github.com/labib0x9/ffgif/internal/port/cache"
	go_redis "github.com/redis/go-redis/v9"
)

type redis struct {
	client *go_redis.Client
}

func NewCache(client *go_redis.Client) cache.Cache {
	return &redis{
		client: client,
	}
}

func (r *redis) Set(ctx context.Context, key string, value string, expire time.Duration) error {
	return r.client.Set(
		ctx,
		key,
		value,
		expire,
	).Err()
}

func (r *redis) Get(ctx context.Context, key string) (string, error) {
	val, err := r.client.Get(ctx, key).Result()
	if err != nil {
		if errors.Is(err, go_redis.Nil) {
			return "", cache.ErrCacheMiss
		}
		return "", err
	}
	return val, nil
}

// Healthy pings Redis.
func (r *redis) Healthy(ctx context.Context) error { return r.client.Ping(ctx).Err() }
