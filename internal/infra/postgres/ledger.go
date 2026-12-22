package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/usage"
	"github.com/hammadallauddin/switchyard/internal/infra/postgres/queries"
)

// unlockTimeout bounds releasing the retention lock after a prune.
const unlockTimeout = 5 * time.Second

// errNotUnlocked: the retention lock was not held when released.
var errNotUnlocked = errors.New("retention lock was not held")

// Ledger stores usage events and the totals reports read: spend per team,
// day and model, and when each key was last used. It is safe for
// concurrent use.
type Ledger struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewLedger returns a ledger on pool; now stamps when events are recorded.
func NewLedger(pool *pgxpool.Pool, now func() time.Time) *Ledger {
	return &Ledger{pool: pool, now: now}
}

// Record stores event and adds it to the totals, in one transaction. An
// event already stored (a redelivery, found by its ID) changes nothing:
// inserted is false.
func (l *Ledger) Record(ctx context.Context, event usage.Event) (inserted bool, err error) {
	occurredAt := event.OccurredAt.UTC()
	err = pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
		query := queries.New(tx)
		rows, err := query.InsertUsageEvent(ctx, queries.InsertUsageEventParams{
			EventID: event.ID, RequestID: event.RequestID, TeamID: event.TeamID, KeyID: event.KeyID,
			Provider: event.Provider, Model: event.Model,
			PromptTokens: clampInt32(event.PromptTokens), CompletionTokens: clampInt32(event.CompletionTokens),
			ReasoningTokens: clampInt32(event.ReasoningTokens), CostMicros: int64(event.Cost),
			UsageEstimated: event.UsageEstimated, Status: int16(min(max(event.Status, 0), math.MaxInt16)),
			LatencyMs:     clampInt32(int(event.Latency.Milliseconds())),
			FallbackCount: clampInt32(event.FallbackCount), Streamed: event.Streamed,
			OccurredAt: occurredAt, RecordedAt: l.now().UTC(),
		})
		if err != nil {
			return fmt.Errorf("insert usage event %s: %w", event.ID, err)
		}
		if rows == 0 {
			return nil // a redelivery
		}
		inserted = true
		if err := query.AddDailySpend(ctx, queries.AddDailySpendParams{
			TeamID: event.TeamID, Day: usage.DayOf(occurredAt),
			Model: event.Model, PromptTokens: int64(event.PromptTokens),
			CompletionTokens: int64(event.CompletionTokens), CostMicros: int64(event.Cost),
		}); err != nil {
			return fmt.Errorf("add usage event %s to daily spend: %w", event.ID, err)
		}
		if err := query.TouchKeyActivity(ctx, queries.TouchKeyActivityParams{
			KeyID: event.KeyID, TeamID: event.TeamID, LastUsedAt: occurredAt,
		}); err != nil {
			return fmt.Errorf("record use of key %s: %w", event.KeyID, err)
		}
		return nil
	})
	if err != nil {
		return false, err //nolint:wrapcheck // the callback's errors are already wrapped
	}
	return inserted, nil
}

// MonthToDate is what teamID spent in the UTC calendar month holding month,
// as far as the ledger has recorded.
func (l *Ledger) MonthToDate(ctx context.Context, teamID string, month time.Time) (budget.Micros, error) {
	period := usage.MonthOf(month)
	spent, err := queries.New(l.pool).SpendBetween(ctx, queries.SpendBetweenParams{
		TeamID: teamID, FromDay: period.From, ToDay: period.To,
	})
	if err != nil {
		return 0, fmt.Errorf("month-to-date spend of team %s: %w", teamID, err)
	}
	return budget.Micros(spent), nil
}

// Report totals spend over period, by group; any grouping but team, model
// or day is ErrInvalidGroupBy.
func (l *Ledger) Report(ctx context.Context, period usage.Period, group usage.GroupBy) ([]usage.Total, error) {
	query := queries.New(l.pool)
	var (
		totals []usage.Total
		err    error
	)
	switch group {
	case usage.ByTeam:
		var rows []queries.SpendByTeamRow
		rows, err = query.SpendByTeam(ctx, queries.SpendByTeamParams{FromDay: period.From, ToDay: period.To})
		totals = toTotals(rows, func(r queries.SpendByTeamRow) queries.SpendByTeamRow { return r })
	case usage.ByModel:
		var rows []queries.SpendByModelRow
		rows, err = query.SpendByModel(ctx, queries.SpendByModelParams{FromDay: period.From, ToDay: period.To})
		totals = toTotals(rows, func(r queries.SpendByModelRow) queries.SpendByTeamRow { return queries.SpendByTeamRow(r) })
	case usage.ByDay:
		var rows []queries.SpendByDayRow
		rows, err = query.SpendByDay(ctx, queries.SpendByDayParams{FromDay: period.From, ToDay: period.To})
		totals = toTotals(rows, func(r queries.SpendByDayRow) queries.SpendByTeamRow { return queries.SpendByTeamRow(r) })
	default:
		return nil, usage.ErrInvalidGroupBy
	}
	if err != nil {
		return nil, fmt.Errorf("spend report by %s: %w", group, err)
	}
	return totals, nil
}

// KeysLastUsed lists when each key that has made a call last did, most
// recent first.
func (l *Ledger) KeysLastUsed(ctx context.Context) ([]usage.KeyActivity, error) {
	rows, err := queries.New(l.pool).KeyActivities(ctx)
	if err != nil {
		return nil, fmt.Errorf("list key activity: %w", err)
	}
	activities := make([]usage.KeyActivity, len(rows))
	for i, row := range rows {
		activities[i] = usage.KeyActivity{KeyID: row.KeyID, TeamID: row.TeamID, LastUsedAt: row.LastUsedAt.UTC()}
	}
	return activities, nil
}

// Prune deletes usage events older than cutoff, batch at a time, leaving
// the totals alone. One replica prunes at a time: if another holds the
// retention lock, Prune returns at once with ran false.
func (l *Ledger) Prune(ctx context.Context, cutoff time.Time, batch int) (deleted int64, ran bool, err error) {
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("acquire a connection to prune: %w", err)
	}
	defer conn.Release()
	query := queries.New(conn) // the lock is per session: every call uses this connection
	locked, err := query.TryLockRetention(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("take the retention lock: %w", err)
	}
	if !locked {
		return 0, false, nil
	}
	defer func() {
		// A fresh context: the lock must be released even if ctx has ended.
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
		defer cancel()
		unlocked, unlockErr := query.UnlockRetention(unlockCtx)
		if unlockErr == nil && !unlocked {
			unlockErr = errNotUnlocked
		}
		if unlockErr != nil {
			// Closing the session releases the lock; the pool replaces it.
			_ = conn.Hijack().Close(unlockCtx)
			err = errors.Join(err, fmt.Errorf("release the retention lock: %w", unlockErr))
		}
	}()
	size := clampInt32(batch)
	for {
		rows, err := query.DeleteUsageEventsBefore(ctx, queries.DeleteUsageEventsBeforeParams{
			Cutoff: cutoff, BatchSize: size,
		})
		deleted += rows
		if err != nil {
			return deleted, true, fmt.Errorf("delete usage events before %s: %w", cutoff.Format(time.RFC3339), err)
		}
		if rows < int64(size) {
			return deleted, true, nil
		}
	}
}

// toTotals maps report rows, which share one shape, to totals.
func toTotals[Row any](rows []Row, shape func(Row) queries.SpendByTeamRow) []usage.Total {
	totals := make([]usage.Total, len(rows))
	for i, row := range rows {
		r := shape(row)
		totals[i] = usage.Total{
			Group: r.Grouping, PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens,
			Cost: budget.Micros(r.CostMicros), Requests: r.Requests,
		}
	}
	return totals
}

// clampInt32 fits v into an int32 column, saturating at its bounds.
func clampInt32(v int) int32 {
	return int32(min(max(v, math.MinInt32), math.MaxInt32))
}
