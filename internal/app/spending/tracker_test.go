package spending

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
)

const team = "team-1"

var errStoreDown = errors.New("store down")

// memoryCounter is the shared store, in memory; down makes every call fail.
type memoryCounter struct {
	mu     sync.Mutex
	totals map[string]budget.Micros
	down   bool
}

func newCounter() *memoryCounter { return &memoryCounter{totals: map[string]budget.Micros{}} }

func (c *memoryCounter) Reserve(
	_ context.Context, key string, amount, limit budget.Micros,
) (ReserveOutcome, budget.Micros, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return 0, 0, errStoreDown
	}
	total, ok := c.totals[key]
	switch {
	case !ok:
		return Missing, 0, nil
	case total+amount > limit:
		return Denied, total, nil
	}
	c.totals[key] = total + amount
	return Reserved, total + amount, nil
}

func (c *memoryCounter) Seed(_ context.Context, key string, total budget.Micros) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return errStoreDown
	}
	if _, ok := c.totals[key]; !ok {
		c.totals[key] = total
	}
	return nil
}

func (c *memoryCounter) Add(_ context.Context, key string, delta budget.Micros) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return errStoreDown
	}
	if _, ok := c.totals[key]; ok {
		c.totals[key] += delta
	}
	return nil
}

func (c *memoryCounter) total(key string) budget.Micros {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totals[key]
}

func (c *memoryCounter) setDown(down bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.down = down
}

// spentSoFar is a SpendSource with a fixed answer.
type spentSoFar budget.Micros

func (s spentSoFar) MonthToDate(context.Context, string, time.Time) (budget.Micros, error) {
	return budget.Micros(s), nil
}

// clock is a settable time.
type clock struct{ now atomic.Pointer[time.Time] }

func newClock(at time.Time) *clock {
	c := &clock{}
	c.set(at)
	return c
}
func (c *clock) Now() time.Time   { return *c.now.Load() }
func (c *clock) set(at time.Time) { c.now.Store(&at) }

func december() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }

const decemberKey = "spend:{team-1}:2026-12"

func newTracker(counter Counter, spend SpendSource, replicas int, now func() time.Time) *Tracker {
	return NewTracker(counter, spend, Options{Replicas: replicas, Now: now}, slog.New(slog.DiscardHandler))
}

func TestReserve_NoBudgetMeansNoLimit(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	reservation, err := newTracker(counter, spentSoFar(0), 1, december).Reserve(t.Context(), team, 0, 1_000_000)
	require.NoError(t, err)
	reservation.Commit(t.Context(), 999)
	assert.Empty(t, counter.totals, "nothing is counted")
}

func TestReserve_SeedsFromSpendSourceWhenMissing(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	_, err := newTracker(counter, spentSoFar(40), 1, december).Reserve(t.Context(), team, 100, 10)
	require.NoError(t, err)
	assert.Equal(t, budget.Micros(50), counter.total(decemberKey), "seeded with 40, then 10 reserved")
}

// ledgerDown is a SpendSource that cannot answer.
type ledgerDown struct{}

func (ledgerDown) MonthToDate(context.Context, string, time.Time) (budget.Micros, error) {
	return 0, errStoreDown
}

func TestReserve_RefusesWhenTheSpendSourceCannotSeed(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	_, err := newTracker(counter, ledgerDown{}, 1, december).Reserve(t.Context(), team, 100, 10)
	require.ErrorIs(t, err, ErrBudgetUnavailable, "the month's spend is unknown, so nothing is left to spend")
	assert.NotContains(t, counter.totals, decemberKey, "the counter is not seeded at zero, which would forgive the spend")
}

func TestReserve_DeniesWhenOverLimit(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	tracker := newTracker(counter, spentSoFar(90), 1, december)
	_, err := tracker.Reserve(t.Context(), team, 100, 10)
	require.NoError(t, err)
	_, err = tracker.Reserve(t.Context(), team, 100, 1)
	require.ErrorIs(t, err, ErrBudgetExceeded)
	assert.Equal(t, budget.Micros(100), counter.total(decemberKey), "a denied reservation adds nothing")
}

func TestReserve_ConcurrentAtBoundary(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	tracker := newTracker(counter, spentSoFar(0), 1, december)
	var reserved atomic.Int64
	var callers sync.WaitGroup
	for range 50 {
		callers.Go(func() {
			if _, err := tracker.Reserve(t.Context(), team, 100, 10); err == nil {
				reserved.Add(1)
			}
		})
	}
	callers.Wait()
	assert.Equal(t, int64(10), reserved.Load())
	assert.Equal(t, budget.Micros(100), counter.total(decemberKey))
}

func TestCommit_ReplacesReservationWithActual(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	tracker := newTracker(counter, spentSoFar(0), 1, december)
	reservation, err := tracker.Reserve(t.Context(), team, 100, 30)
	require.NoError(t, err)
	reservation.Commit(t.Context(), 12)
	reservation.Commit(t.Context(), 12) // a second settle is ignored
	assert.Equal(t, budget.Micros(12), counter.total(decemberKey))

	released, err := tracker.Reserve(t.Context(), team, 100, 30)
	require.NoError(t, err)
	released.Release(t.Context())
	assert.Equal(t, budget.Micros(12), counter.total(decemberKey), "a failed call costs nothing")
}

func TestCommit_UsesReservationMonth(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	now := newClock(time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC))
	tracker := newTracker(counter, spentSoFar(0), 1, now.Now)
	reservation, err := tracker.Reserve(t.Context(), team, 100, 30)
	require.NoError(t, err)
	now.set(time.Date(2027, 1, 1, 0, 0, 1, 0, time.UTC)) // the call ends next month
	reservation.Commit(t.Context(), 20)
	assert.Equal(t, budget.Micros(20), counter.total(decemberKey))
	assert.Zero(t, counter.total("spend:{team-1}:2027-01"))
}

func TestDegraded_EnforcesLocalShare(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	tracker := newTracker(counter, spentSoFar(50), 2, december)
	_, err := tracker.Reserve(t.Context(), team, 100, 10) // the store says 60 of 100 spent
	require.NoError(t, err)

	counter.setDown(true)
	_, err = tracker.Reserve(t.Context(), team, 100, 20) // this replica's share: (100-60)/2 = 20
	require.NoError(t, err)
	assert.True(t, tracker.Degraded())
	_, err = tracker.Reserve(t.Context(), team, 100, 1)
	require.ErrorIs(t, err, ErrBudgetExceeded)
}

func TestDegraded_UnavailableWithoutHistory(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	counter.setDown(true)
	_, err := newTracker(counter, spentSoFar(0), 2, december).Reserve(t.Context(), team, 100, 1)
	require.ErrorIs(t, err, ErrBudgetUnavailable)
}

func TestDegraded_FlushesOnRecovery(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	tracker := newTracker(counter, spentSoFar(0), 1, december)
	_, err := tracker.Reserve(t.Context(), team, 100, 10)
	require.NoError(t, err)

	counter.setDown(true)
	local, err := tracker.Reserve(t.Context(), team, 100, 30)
	require.NoError(t, err)
	local.Commit(t.Context(), 25) // spent 25 while the store was down

	counter.setDown(false)
	_, err = tracker.Reserve(t.Context(), team, 100, 5)
	require.NoError(t, err)
	assert.False(t, tracker.Degraded())
	assert.Equal(t, budget.Micros(10+25+5), counter.total(decemberKey), "the local spend reached the store")
}

func TestCommit_KeepsTheSettlementWhenTheStoreFails(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	tracker := newTracker(counter, spentSoFar(0), 1, december)
	reservation, err := tracker.Reserve(t.Context(), team, 100, 30)
	require.NoError(t, err)

	counter.setDown(true)
	reservation.Commit(t.Context(), 10) // -20, kept for later
	counter.setDown(false)
	_, err = tracker.Reserve(t.Context(), team, 100, 1)
	require.NoError(t, err)
	assert.Equal(t, budget.Micros(10+1), counter.total(decemberKey))
}

func TestReservation_KnowsTheMonthTotal(t *testing.T) {
	t.Parallel()
	counter := newCounter()
	tracker := newTracker(counter, spentSoFar(50), 2, december)
	fromStore, err := tracker.Reserve(t.Context(), team, 100, 10)
	require.NoError(t, err)
	assert.Equal(t, budget.Micros(60), fromStore.MonthTotal(), "50 spent, 10 reserved")

	counter.setDown(true)
	local, err := tracker.Reserve(t.Context(), team, 100, 15)
	require.NoError(t, err)
	assert.Equal(t, budget.Micros(75), local.MonthTotal(), "the last known total and this replica's reservations")

	unlimited, err := tracker.Reserve(t.Context(), team, 0, 15)
	require.NoError(t, err)
	assert.Zero(t, unlimited.MonthTotal(), "no budget, nothing counted")
}
