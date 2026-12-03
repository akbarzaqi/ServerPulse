package platform

import "github.com/redis/go-redis/v9"

// NewRedis creates a Redis client configured for the given address and password.
func NewRedis(addr, password string) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: password,
	})
}
