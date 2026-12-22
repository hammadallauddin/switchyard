package platform

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// ValkeyServer is where Valkey is and who the service logs in as.
type ValkeyServer struct {
	Addr     string // host:port
	Username string // ACL user; empty for the default user
	Password Secret
}

// Valkey sits on every gateway request, so a slow or dead server must fail
// fast: callers then fall back (the rate limit fails open, budgets spend
// from the local share) instead of holding the request.
const (
	valkeyDialTimeout = 500 * time.Millisecond
	valkeyIOTimeout   = 250 * time.Millisecond
	valkeyMaxRetries  = 1
)

// OpenValkey connects to Valkey (it speaks the Redis protocol, so the Redis
// client is used) and checks it answers. Close the client when done.
func OpenValkey(ctx context.Context, server ValkeyServer) (*redis.Client, error) {
	client := redis.NewClient(&redis.Options{
		Addr:         server.Addr,
		Username:     server.Username,
		Password:     server.Password.Reveal(),
		DialTimeout:  valkeyDialTimeout,
		ReadTimeout:  valkeyIOTimeout,
		WriteTimeout: valkeyIOTimeout,
		MaxRetries:   valkeyMaxRetries,
	})
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("ping valkey at %s: %w", server.Addr, err)
	}
	return client, nil
}
