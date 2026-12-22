//go:build integration

package valkey

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/spending"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
)

func spendKey() string { return "spend:{" + uuid.NewString() + "}:2026-12" }

func TestSpendCounter_MissingUntilSeeded(t *testing.T) {
	t.Parallel()
	counter, key := NewSpendCounter(client), spendKey()
	outcome, _, err := counter.Reserve(t.Context(), key, 10, 100)
	require.NoError(t, err)
	assert.Equal(t, spending.Missing, outcome)

	require.NoError(t, counter.Seed(t.Context(), key, 40))
	require.NoError(t, counter.Seed(t.Context(), key, 0), "a second seed changes nothing")
	outcome, total, err := counter.Reserve(t.Context(), key, 10, 100)
	require.NoError(t, err)
	assert.Equal(t, spending.Reserved, outcome)
	assert.Equal(t, budget.Micros(50), total)

	ttl, err := client.TTL(t.Context(), key).Result()
	require.NoError(t, err)
	assert.Equal(t, spendExpiry, ttl)
}

func TestSpendCounter_DeniesOverTheLimit(t *testing.T) {
	t.Parallel()
	counter, key := NewSpendCounter(client), spendKey()
	require.NoError(t, counter.Seed(t.Context(), key, 95))
	outcome, total, err := counter.Reserve(t.Context(), key, 10, 100)
	require.NoError(t, err)
	assert.Equal(t, spending.Denied, outcome)
	assert.Equal(t, budget.Micros(95), total, "nothing added")
}

func TestSpendCounter_ConcurrentAtTheBoundary(t *testing.T) {
	t.Parallel()
	counter, key := NewSpendCounter(client), spendKey()
	require.NoError(t, counter.Seed(t.Context(), key, 0))
	var reserved atomic.Int64
	var callers sync.WaitGroup
	for range 50 {
		callers.Go(func() {
			outcome, _, err := counter.Reserve(t.Context(), key, 10, 100)
			if err != nil {
				t.Error(err) // not require: this is not the test's goroutine
			}
			if outcome == spending.Reserved {
				reserved.Add(1)
			}
		})
	}
	callers.Wait()
	assert.Equal(t, int64(10), reserved.Load())
}

func TestSpendCounter_AddChangesOnlyAnExistingMonth(t *testing.T) {
	t.Parallel()
	counter, key := NewSpendCounter(client), spendKey()
	require.NoError(t, counter.Add(t.Context(), key, 5))
	exists, err := client.Exists(t.Context(), key).Result()
	require.NoError(t, err)
	assert.Zero(t, exists, "no counter made from a settlement alone")

	require.NoError(t, counter.Seed(t.Context(), key, 30))
	require.NoError(t, counter.Add(t.Context(), key, -12))
	total, err := client.Get(t.Context(), key).Int64()
	require.NoError(t, err)
	assert.Equal(t, int64(18), total)
}
