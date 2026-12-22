// Package valkey keeps the gateway's shared, fast-changing state in Valkey:
// the per-team rate limit buckets and, later, the monthly spend counters.
// Every replica uses the same keys, so limits hold across replicas.
package valkey

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
)

//go:embed token_bucket.lua
var tokenBucketSource string

// tokenBucket is the rate limit script; go-redis runs it by its SHA and
// loads it on first use.
var tokenBucket = redis.NewScript(tokenBucketSource) //nolint:gochecknoglobals // a compiled constant

// errBadReply means the script answered in an unexpected shape.
var errBadReply = errors.New("unexpected reply from the token bucket script")

// Limiter is a token bucket per team, in Valkey.
type Limiter struct {
	client redis.Scripter
	now    func() time.Time
}

// NewLimiter returns a limiter on client. now is the clock the buckets
// refill by; replicas should keep their clocks in sync (NTP).
func NewLimiter(client redis.Scripter, now func() time.Time) *Limiter {
	return &Limiter{client: client, now: now}
}

// Allow takes a token from teamID's bucket. When none is left it reports
// false and how long until one is.
func (l *Limiter) Allow(ctx context.Context, teamID string, limits tenancy.Limits) (bool, time.Duration, error) {
	reply, err := tokenBucket.Run(ctx, l.client, []string{"ratelimit:{" + teamID + "}"},
		limits.RPS, limits.Burst, l.now().UnixMilli()).Int64Slice()
	if err != nil {
		return false, 0, fmt.Errorf("rate limit team %s: %w", teamID, err)
	}
	if len(reply) != 2 { //nolint:mnd // {allowed, wait}
		return false, 0, fmt.Errorf("rate limit team %s: %w", teamID, errBadReply)
	}
	return reply[0] == 1, time.Duration(reply[1]) * time.Millisecond, nil
}
