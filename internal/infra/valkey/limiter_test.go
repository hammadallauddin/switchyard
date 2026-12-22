//go:build integration

package valkey

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
	"github.com/hammadallauddin/switchyard/internal/platform"
	"github.com/hammadallauddin/switchyard/internal/testutil"
)

const testPassword = "valkey-test-password"

// client is shared by every test; each test uses its own team, so its own key.
var client *redis.Client //nolint:gochecknoglobals // set once by TestMain

func TestMain(m *testing.M) { os.Exit(runIntegration(m)) }

func runIntegration(m *testing.M) int {
	ctx := context.Background()
	server, err := testutil.StartValkey(ctx, 0, testPassword)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = server.Stop(context.Background()) }()
	if client, err = platform.OpenValkey(ctx, platform.ValkeyServer{
		Addr: server.Addr, Username: testutil.ValkeyUser, Password: testPassword,
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = client.Close() }()
	return m.Run()
}

// clock is a test clock that only moves when told.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newLimiter() (*Limiter, *clock, string) {
	testClock := &clock{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
	return NewLimiter(client, testClock.Now), testClock, uuid.NewString()
}

func TestAllow_BurstThenDeny(t *testing.T) {
	t.Parallel()
	limiter, _, team := newLimiter()
	limits := tenancy.Limits{RPS: 2, Burst: 3}
	for range 3 {
		allowed, _, err := limiter.Allow(t.Context(), team, limits)
		require.NoError(t, err)
		require.True(t, allowed)
	}
	allowed, wait, err := limiter.Allow(t.Context(), team, limits)
	require.NoError(t, err)
	assert.False(t, allowed)
	assert.Equal(t, 500*time.Millisecond, wait, "one token at 2 a second")
}

func TestAllow_RefillsOverTime(t *testing.T) {
	t.Parallel()
	limiter, testClock, team := newLimiter()
	limits := tenancy.Limits{RPS: 2, Burst: 2}
	for range 2 {
		_, _, err := limiter.Allow(t.Context(), team, limits)
		require.NoError(t, err)
	}
	testClock.advance(500 * time.Millisecond) // one token back
	allowed, _, err := limiter.Allow(t.Context(), team, limits)
	require.NoError(t, err)
	assert.True(t, allowed)
	allowed, _, err = limiter.Allow(t.Context(), team, limits)
	require.NoError(t, err)
	assert.False(t, allowed)

	testClock.advance(time.Hour) // refills only up to the burst
	for range 2 {
		allowed, _, err = limiter.Allow(t.Context(), team, limits)
		require.NoError(t, err)
		assert.True(t, allowed)
	}
	allowed, _, err = limiter.Allow(t.Context(), team, limits)
	require.NoError(t, err)
	assert.False(t, allowed)
}

func TestAllow_ConcurrentCallsAreAtomic(t *testing.T) {
	t.Parallel()
	limiter, _, team := newLimiter()
	var allowedCount atomic.Int64
	var callers sync.WaitGroup
	for range 100 {
		callers.Go(func() {
			allowed, _, err := limiter.Allow(t.Context(), team, tenancy.Limits{RPS: 1, Burst: 10})
			if err != nil {
				t.Error(err) // not require: this is not the test's goroutine
			}
			if allowed {
				allowedCount.Add(1)
			}
		})
	}
	callers.Wait()
	assert.Equal(t, int64(10), allowedCount.Load(), "exactly the burst, never more")
}

func TestAllow_TeamsHaveTheirOwnBuckets(t *testing.T) {
	t.Parallel()
	limiter, _, team := newLimiter()
	limits := tenancy.Limits{RPS: 1, Burst: 1}
	allowed, _, err := limiter.Allow(t.Context(), team, limits)
	require.NoError(t, err)
	require.True(t, allowed)
	allowed, _, err = limiter.Allow(t.Context(), uuid.NewString(), limits)
	require.NoError(t, err)
	assert.True(t, allowed, "another team is not limited by this one")
}

func TestAllow_FailsWhenValkeyIsDown(t *testing.T) {
	t.Parallel()
	down := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	t.Cleanup(func() { _ = down.Close() })
	_, _, err := NewLimiter(down, time.Now).Allow(t.Context(), "team", tenancy.Limits{RPS: 1, Burst: 1})
	require.Error(t, err)
}
