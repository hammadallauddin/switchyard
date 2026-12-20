package platform

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLifecycle_ClosesInReverseOrder(t *testing.T) {
	t.Parallel()
	var order []string
	lifecycle := NewLifecycle(slog.New(slog.DiscardHandler))
	for _, name := range []string{"postgres", "nats", "redis"} {
		lifecycle.OnShutdown(name, func(context.Context) error {
			order = append(order, name)
			return nil
		})
	}
	require.NoError(t, lifecycle.Shutdown(context.Background()))
	assert.Equal(t, []string{"redis", "nats", "postgres"}, order)
}

func TestLifecycle_JoinsErrorsAndRunsAll(t *testing.T) {
	t.Parallel()
	errA, errB := errors.New("a failed"), errors.New("b failed")
	ran := 0
	lifecycle := NewLifecycle(slog.New(slog.DiscardHandler))
	lifecycle.OnShutdown("a", func(context.Context) error { ran++; return errA })
	lifecycle.OnShutdown("b", func(context.Context) error { ran++; return errB })
	err := lifecycle.Shutdown(context.Background())
	assert.Equal(t, 2, ran)
	require.ErrorIs(t, err, errA)
	assert.ErrorIs(t, err, errB)
}

func TestLifecycle_SecondShutdownIsNoop(t *testing.T) {
	t.Parallel()
	calls := 0
	lifecycle := NewLifecycle(slog.New(slog.DiscardHandler))
	lifecycle.OnShutdown("x", func(context.Context) error { calls++; return nil })
	require.NoError(t, lifecycle.Shutdown(context.Background()))
	require.NoError(t, lifecycle.Shutdown(context.Background()))
	assert.Equal(t, 1, calls)
}
