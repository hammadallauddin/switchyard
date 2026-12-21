package routing_test

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/hammadallauddin/switchyard/internal/app/routing"
)

func TestBackoff_FullJitterBounds(t *testing.T) {
	t.Parallel()
	const (
		base     = 100 * time.Millisecond
		maxDelay = time.Second
	)
	tests := map[string]struct {
		attempt int
		ceiling time.Duration
	}{
		"first retry":      {attempt: 0, ceiling: base},
		"second retry":     {attempt: 1, ceiling: 2 * base},
		"third retry":      {attempt: 2, ceiling: 4 * base},
		"capped":           {attempt: 4, ceiling: maxDelay},
		"far past the cap": {attempt: 200, ceiling: maxDelay},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Zero(t, routing.Backoff(tc.attempt, base, maxDelay, func() float64 { return 0 }))
			almostOne := func() float64 { return 0.999999 }
			assert.InDelta(t, float64(tc.ceiling), float64(routing.Backoff(tc.attempt, base, maxDelay, almostOne)),
				float64(time.Microsecond))
			for range 100 {
				delay := routing.Backoff(tc.attempt, base, maxDelay, rand.Float64)
				assert.GreaterOrEqual(t, delay, time.Duration(0))
				assert.Less(t, delay, tc.ceiling)
			}
		})
	}
}

func TestBackoff_BaseAboveMaxIsCapped(t *testing.T) {
	t.Parallel()
	assert.InDelta(t, float64(time.Second),
		float64(routing.Backoff(0, time.Minute, time.Second, func() float64 { return 0.999999 })), float64(time.Microsecond))
}
