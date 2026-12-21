package routing_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/hammadallauddin/switchyard/internal/app/routing"
)

const cooldown = 30 * time.Second

// clock is a fake clock that only moves when told to.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// tripped returns a breaker that has just opened.
func tripped(t *testing.T, clk *clock) *routing.Breaker {
	t.Helper()
	breaker := routing.NewBreaker(2, cooldown, clk.Now)
	breaker.Failure()
	breaker.Failure()
	assert.Equal(t, routing.Open, breaker.State())
	return breaker
}

func TestState_String(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "closed", routing.Closed.String())
	assert.Equal(t, "open", routing.Open.String())
	assert.Equal(t, "half_open", routing.HalfOpen.String())
	assert.Equal(t, "unknown", routing.State(9).String())
}

func TestBreaker_OpensAfterNFailures(t *testing.T) {
	t.Parallel()
	breaker := routing.NewBreaker(3, cooldown, newClock().Now)

	breaker.Failure()
	breaker.Failure()
	assert.Equal(t, routing.Closed, breaker.State())
	assert.True(t, breaker.Allow())

	breaker.Failure()
	assert.Equal(t, routing.Open, breaker.State())
	assert.False(t, breaker.Allow())
}

func TestBreaker_SuccessResetsCount(t *testing.T) {
	t.Parallel()
	breaker := routing.NewBreaker(3, cooldown, newClock().Now)

	breaker.Failure()
	breaker.Failure()
	breaker.Success()
	breaker.Failure()
	breaker.Failure()

	assert.Equal(t, routing.Closed, breaker.State(), "only consecutive failures count")
}

func TestBreaker_HalfOpenAfterCooldown(t *testing.T) {
	t.Parallel()
	clk := newClock()
	breaker := tripped(t, clk)

	clk.Advance(cooldown - time.Second)
	assert.False(t, breaker.Allow(), "still cooling down")

	clk.Advance(time.Second)
	assert.True(t, breaker.Allow(), "one trial after the cooldown")
	assert.Equal(t, routing.HalfOpen, breaker.State())
	assert.False(t, breaker.Allow(), "exactly one trial at a time")
}

func TestBreaker_HalfOpenSuccessCloses(t *testing.T) {
	t.Parallel()
	clk := newClock()
	breaker := tripped(t, clk)
	clk.Advance(cooldown)
	assert.True(t, breaker.Allow())

	breaker.Success()

	assert.Equal(t, routing.Closed, breaker.State())
	assert.True(t, breaker.Allow())
}

func TestBreaker_HalfOpenFailureReopens(t *testing.T) {
	t.Parallel()
	clk := newClock()
	breaker := tripped(t, clk)
	clk.Advance(cooldown)
	assert.True(t, breaker.Allow())

	breaker.Failure()

	assert.Equal(t, routing.Open, breaker.State())
	assert.False(t, breaker.Allow(), "a new cooldown starts")
	clk.Advance(cooldown)
	assert.True(t, breaker.Allow())
}

func TestBreaker_UnreportedTrialFreesTheSlot(t *testing.T) {
	t.Parallel()
	clk := newClock()
	breaker := tripped(t, clk)
	clk.Advance(cooldown)
	assert.True(t, breaker.Allow()) // a trial whose caller went away without reporting

	assert.False(t, breaker.Allow())
	clk.Advance(cooldown)
	assert.True(t, breaker.Allow(), "otherwise the breaker would stay half-open forever")
}

func TestBreaker_Concurrent(t *testing.T) {
	t.Parallel()
	clk := newClock()
	breaker := tripped(t, clk)
	clk.Advance(cooldown)

	var wg sync.WaitGroup
	allowed := make(chan bool, 100)
	for range 100 {
		wg.Go(func() {
			ok := breaker.Allow()
			allowed <- ok
			breaker.Failure()
			breaker.Success()
			_ = breaker.State()
		})
	}
	wg.Wait()
	close(allowed)

	trials := 0
	for ok := range allowed {
		if ok {
			trials++
		}
	}
	assert.GreaterOrEqual(t, trials, 1, "the half-open breaker let a trial through")
}
