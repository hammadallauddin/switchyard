package access

import (
	"context"
	"log/slog"
	"time"
)

const (
	// defaultPoll is how often the snapshot is reloaded without a change
	// signal; it bounds staleness if a signal is missed.
	defaultPoll = 30 * time.Second
	// defaultRetry is the wait between attempts at the first load.
	defaultRetry = time.Second
)

// SyncerOptions tunes a Syncer; zero values take the defaults.
type SyncerOptions struct {
	Poll  time.Duration    // reload interval; default 30s
	Retry time.Duration    // wait between first-load attempts; default 1s
	Now   func() time.Time // the clock; default time.Now
}

// Syncer keeps a Store's snapshot current: it loads on start (retrying
// until it succeeds), then on every change signal and every poll. A failed
// reload keeps the old snapshot, so the gateway keeps serving.
type Syncer struct {
	load  Loader
	store *Store
	opts  SyncerOptions
	log   *slog.Logger
}

// NewSyncer returns a Syncer that loads with load into store.
func NewSyncer(load Loader, store *Store, opts SyncerOptions, log *slog.Logger) *Syncer {
	if opts.Poll <= 0 {
		opts.Poll = defaultPoll
	}
	if opts.Retry <= 0 {
		opts.Retry = defaultRetry
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Syncer{load: load, store: store, opts: opts, log: log}
}

// Run syncs until ctx ends. A value on changes (the control plane changed a
// team or key) triggers a reload.
func (s *Syncer) Run(ctx context.Context, changes <-chan struct{}) {
	retry := time.NewTicker(s.opts.Retry)
	defer retry.Stop()
	for !s.reload(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
		}
	}
	retry.Stop()

	poll := time.NewTicker(s.opts.Poll)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-poll.C:
		}
		s.reload(ctx)
	}
}

// reload loads a fresh snapshot and reports whether it succeeded.
func (s *Syncer) reload(ctx context.Context) bool {
	credentials, err := s.load.Credentials(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.WarnContext(ctx, "access snapshot reload failed; keeping the old one", slog.Any("error", err))
		}
		return false
	}
	s.store.set(NewSnapshot(credentials), s.opts.Now())
	return true
}
