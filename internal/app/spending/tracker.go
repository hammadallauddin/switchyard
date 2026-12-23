// Package spending holds each team to its monthly budget. Before a model
// call, the most it can cost is reserved against the team's spend for the
// month; after it, the reservation is replaced by what it really cost. The
// counters live in a shared store (Valkey) so every replica sees one total.
// If the store fails, each replica keeps serving on its share of what was
// left, and adds what it spent back to the store once it answers again.
package spending

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
)

// Outcomes of Reserve that the caller tells the client about.
var (
	ErrBudgetExceeded    = errors.New("monthly budget exceeded")
	ErrBudgetUnavailable = errors.New("budget store unavailable and no recent spend known")
)

// errStillMissing means the month's counter was missing even after seeding.
var errStillMissing = errors.New("spend counter missing after seeding")

// ReserveOutcome is what the counter did with a reservation.
type ReserveOutcome int

// The counter's answers.
const (
	Reserved ReserveOutcome = iota // added; the total is the new spend
	Denied                         // would pass the limit; the total is the spend
	Missing                        // no counter for the month yet
)

// Counter is the shared spend store; valkey.SpendCounter is one.
type Counter interface {
	// Reserve adds amount to key if the total stays within limit.
	Reserve(ctx context.Context, key string, amount, limit budget.Micros) (ReserveOutcome, budget.Micros, error)
	// Seed creates key at total unless it exists.
	Seed(ctx context.Context, key string, total budget.Micros) error
	// Add changes an existing key by delta.
	Add(ctx context.Context, key string, delta budget.Micros) error
}

// SpendSource knows what a team really spent in a month (the ledger); it
// seeds a month's counter when the store has none.
type SpendSource interface {
	MonthToDate(ctx context.Context, teamID string, month time.Time) (budget.Micros, error)
}

// Options tunes a Tracker.
type Options struct {
	// Replicas is how many gateway replicas share a budget while the store
	// is down; each may spend 1/Replicas of what was left. Default 1.
	Replicas int
	Now      func() time.Time
}

// Tracker reserves and settles spend against monthly budgets.
type Tracker struct {
	counter Counter
	spend   SpendSource
	opts    Options
	log     *slog.Logger

	mu       sync.Mutex
	months   map[string]*month // by counter key
	degraded bool
}

// month is what this replica knows of one team's month.
type month struct {
	known   budget.Micros // the total the store last reported
	pending budget.Micros // spent here but not yet added to the store
}

// NewTracker returns a tracker over counter, seeding from spend.
func NewTracker(counter Counter, spend SpendSource, opts Options, log *slog.Logger) *Tracker {
	if opts.Replicas < 1 {
		opts.Replicas = 1
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Tracker{counter: counter, spend: spend, opts: opts, log: log, months: map[string]*month{}}
}

// Degraded reports whether the store failed on its last use.
func (t *Tracker) Degraded() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.degraded
}

// Reserve holds amount of teamID's monthly limit until the reservation is
// committed or released. A limit of zero means no budget.
func (t *Tracker) Reserve(ctx context.Context, teamID string, limit, amount budget.Micros) (*Reservation, error) {
	if limit <= 0 {
		return &Reservation{}, nil
	}
	now := t.opts.Now().UTC()
	key := fmt.Sprintf("spend:{%s}:%s", teamID, now.Format("2006-01"))
	t.flush(ctx, key)

	outcome, total, err := t.counter.Reserve(ctx, key, amount, limit)
	if err == nil && outcome == Missing {
		outcome, total, err = t.seedAndRetry(ctx, teamID, now, key, amount, limit)
	}
	if err != nil {
		return t.reserveLocally(ctx, key, limit, amount, err)
	}
	t.remember(key, total)
	if outcome == Denied {
		return nil, ErrBudgetExceeded
	}
	return &Reservation{tracker: t, key: key, amount: amount, total: total}, nil
}

// seedAndRetry creates the month's counter from the spend source, then
// reserves again.
func (t *Tracker) seedAndRetry(
	ctx context.Context, teamID string, now time.Time, key string, amount, limit budget.Micros,
) (ReserveOutcome, budget.Micros, error) {
	spent, err := t.spend.MonthToDate(ctx, teamID, now)
	if err != nil {
		return 0, 0, fmt.Errorf("month-to-date spend of team %s: %w", teamID, err)
	}
	if err := t.counter.Seed(ctx, key, spent); err != nil {
		return 0, 0, err
	}
	outcome, total, err := t.counter.Reserve(ctx, key, amount, limit)
	if err == nil && outcome == Missing {
		err = errStillMissing
	}
	return outcome, total, err
}

// reserveLocally serves a reservation from this replica's share while the
// store is down. With no known total for the month it cannot tell what is
// left, so it refuses.
func (t *Tracker) reserveLocally(
	ctx context.Context, key string, limit, amount budget.Micros, cause error,
) (*Reservation, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.degraded {
		t.log.WarnContext(ctx, "budget store unavailable; spending from each replica's share", slog.Any("error", cause))
	}
	t.degraded = true
	state, ok := t.months[key]
	if !ok {
		return nil, ErrBudgetUnavailable
	}
	share := (limit - state.known) / budget.Micros(t.opts.Replicas)
	if state.pending+amount > share {
		return nil, ErrBudgetExceeded
	}
	state.pending += amount
	return &Reservation{tracker: t, key: key, amount: amount, local: true, total: state.known + state.pending}, nil
}

// remember records the store's total for key and that the store answers.
func (t *Tracker) remember(key string, total budget.Micros) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.degraded = false
	state, ok := t.months[key]
	if !ok {
		state = &month{}
		t.months[key] = state
	}
	state.known = total
}

// flush adds what this replica spent while the store was down back to it.
func (t *Tracker) flush(ctx context.Context, key string) {
	t.mu.Lock()
	state, ok := t.months[key]
	if !ok || state.pending == 0 {
		t.mu.Unlock()
		return
	}
	pending := state.pending
	state.pending = 0
	t.mu.Unlock()

	if err := t.counter.Add(ctx, key, pending); err != nil {
		t.addPending(key, pending) // still down: keep it for next time
	}
}

// settle changes key by delta: in the store, or locally while it is down.
func (t *Tracker) settle(ctx context.Context, key string, delta budget.Micros, local bool) {
	if delta == 0 {
		return
	}
	if !local {
		if err := t.counter.Add(ctx, key, delta); err == nil {
			return
		}
	}
	t.addPending(key, delta)
}

func (t *Tracker) addPending(key string, delta budget.Micros) {
	t.mu.Lock()
	defer t.mu.Unlock()
	state, ok := t.months[key]
	if !ok {
		state = &month{}
		t.months[key] = state
	}
	state.pending += delta
}

// Reservation is spend held for one call. Commit or Release it exactly once.
type Reservation struct {
	tracker *Tracker // nil when the team has no budget
	key     string
	amount  budget.Micros
	local   bool
	total   budget.Micros // the month's spend with this reservation, as known when made
	once    sync.Once
}

// MonthTotal is the team's spend this month, reservations in flight
// included, as known when this one was made; 0 when the team has no
// budget.
func (r *Reservation) MonthTotal() budget.Micros { return r.total }

// Commit replaces the reservation with what the call really cost, in the
// month it was reserved in.
func (r *Reservation) Commit(ctx context.Context, actual budget.Micros) {
	if r.tracker == nil {
		return
	}
	r.once.Do(func() { r.tracker.settle(ctx, r.key, actual-r.amount, r.local) })
}

// Release gives the reservation back: the call cost nothing.
func (r *Reservation) Release(ctx context.Context) { r.Commit(ctx, 0) }
