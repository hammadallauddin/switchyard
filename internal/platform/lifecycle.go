package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
)

// Lifecycle closes dependencies in reverse order of registration.
type Lifecycle struct {
	log     *slog.Logger
	mu      sync.Mutex
	closers []namedCloser
	done    bool
}

type namedCloser struct {
	name string
	fn   func(context.Context) error
}

// NewLifecycle returns an empty Lifecycle that logs each step to log.
func NewLifecycle(log *slog.Logger) *Lifecycle {
	return &Lifecycle{log: log}
}

// OnShutdown registers fn to run during Shutdown under the given name.
func (l *Lifecycle) OnShutdown(name string, fn func(context.Context) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closers = append(l.closers, namedCloser{name: name, fn: fn})
}

// Shutdown runs every closer once, newest first, and joins their errors.
// Later calls do nothing.
func (l *Lifecycle) Shutdown(ctx context.Context) error {
	l.mu.Lock()
	if l.done {
		l.mu.Unlock()
		return nil
	}
	l.done = true
	closers := l.closers
	l.mu.Unlock()

	var errs []error
	for _, closer := range slices.Backward(closers) {
		if err := closer.fn(ctx); err != nil {
			errs = append(errs, fmt.Errorf("close %s: %w", closer.name, err))
			continue
		}
		l.log.InfoContext(ctx, "closed", "component", closer.name)
	}
	return errors.Join(errs...)
}
