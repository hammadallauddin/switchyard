//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

// usageEvent is a call by teamID's key keyID at occurredAt costing cost.
func usageEvent(teamID, keyID, model string, occurredAt time.Time, cost budget.Micros) usage.Event {
	return usage.Event{
		ID: uuid.Must(uuid.NewV7()).String(), RequestID: "req-" + uuid.NewString(), TeamID: teamID, KeyID: keyID,
		Provider: "gemini-primary", Model: model, PromptTokens: 10, CompletionTokens: 5, Cost: cost,
		Status: 200, Latency: 1200 * time.Millisecond, OccurredAt: occurredAt,
	}
}

func record(t *testing.T, ledger *Ledger, events ...usage.Event) {
	t.Helper()
	for _, event := range events {
		inserted, err := ledger.Record(t.Context(), event)
		require.NoError(t, err)
		require.True(t, inserted)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, query string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(t.Context(), query).Scan(&n))
	return n
}

func TestLedger_RecordIsIdempotentOnEventID(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	ledger := NewLedger(pool, func() time.Time { return testNow })
	team, key := uuid.NewString(), uuid.NewString()
	event := usageEvent(team, key, "flash", testNow, 40)

	record(t, ledger, event)
	inserted, err := ledger.Record(t.Context(), event) // redelivered
	require.NoError(t, err)
	assert.False(t, inserted, "a redelivery is not stored again")

	sameRequest := usageEvent(team, key, "flash", testNow, 2)
	sameRequest.RequestID = event.RequestID // a client reusing its X-Request-ID
	record(t, ledger, sameRequest)

	assert.Equal(t, 2, count(t, pool, "SELECT count(*) FROM usage_events"))
	spent, err := ledger.MonthToDate(t.Context(), team, testNow)
	require.NoError(t, err)
	assert.Equal(t, budget.Micros(42), spent, "each distinct event is counted once")
	var requests int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT requests FROM daily_spend_totals").Scan(&requests))
	assert.Equal(t, 2, requests)
}

func TestLedger_RecordStoresEveryField(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	ledger := NewLedger(pool, func() time.Time { return testNow.Add(time.Second) })
	event := usageEvent(uuid.NewString(), uuid.NewString(), "flash", testNow, 40)
	event.ReasoningTokens, event.UsageEstimated, event.FallbackCount, event.Streamed = 3, true, 1, true
	record(t, ledger, event)

	var (
		requestID, provider, model             string
		prompt, completion, reasoning, latency int
		fallbacks, status                      int
		cost                                   int64
		estimated, streamed                    bool
		occurredAt, recordedAt                 time.Time
	)
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT request_id, provider, model, prompt_tokens,
		completion_tokens, reasoning_tokens, cost_micros, usage_estimated, status, latency_ms, fallback_count,
		streamed, occurred_at, recorded_at FROM usage_events WHERE event_id = $1`, event.ID).Scan(
		&requestID, &provider, &model, &prompt, &completion, &reasoning, &cost, &estimated, &status, &latency,
		&fallbacks, &streamed, &occurredAt, &recordedAt))
	assert.Equal(t, event.RequestID, requestID)
	assert.Equal(t, []any{"gemini-primary", "flash", 10, 5, 3, int64(40), true, 200, 1200, 1, true},
		[]any{provider, model, prompt, completion, reasoning, cost, estimated, status, latency, fallbacks, streamed})
	assert.True(t, testNow.Equal(occurredAt))
	assert.True(t, testNow.Add(time.Second).Equal(recordedAt))
}

func TestLedger_MonthToDateSumsOnlyThatMonth(t *testing.T) {
	t.Parallel()
	ledger := NewLedger(newPool(t), time.Now)
	team, other, key := uuid.NewString(), uuid.NewString(), uuid.NewString()
	december := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	record(t, ledger,
		usageEvent(team, key, "flash", december.Add(-time.Nanosecond), 1000), // November
		usageEvent(team, key, "flash", december, 10),
		usageEvent(team, key, "pro", december.AddDate(0, 0, 30).Add(23*time.Hour), 20), // the 31st
		usageEvent(team, key, "flash", december.AddDate(0, 1, 0), 3000),                // January
		usageEvent(other, key, "flash", december.AddDate(0, 0, 5), 500),                // another team
	)

	spent, err := ledger.MonthToDate(t.Context(), team, december.AddDate(0, 0, 14))
	require.NoError(t, err)
	assert.Equal(t, budget.Micros(30), spent)

	spent, err = ledger.MonthToDate(t.Context(), uuid.NewString(), december)
	require.NoError(t, err)
	assert.Zero(t, spent, "a team with no calls has spent nothing")
}

func TestLedger_ReportGroupBy(t *testing.T) {
	t.Parallel()
	ledger := NewLedger(newPool(t), time.Now)
	teamA, teamB, key := "00000000-0000-7000-8000-00000000000a", "00000000-0000-7000-8000-00000000000b", uuid.NewString()
	first := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	second := first.AddDate(0, 0, 1)
	record(t, ledger,
		usageEvent(teamA, key, "flash", first, 10),
		usageEvent(teamA, key, "pro", second, 20),
		usageEvent(teamB, key, "flash", second, 5),
		usageEvent(teamB, key, "flash", first.AddDate(0, 0, 2), 99), // after the period
	)
	period, err := usage.NewPeriod(first, second)
	require.NoError(t, err)

	tests := map[usage.GroupBy][]usage.Total{
		usage.ByTeam: {
			{Group: teamA, PromptTokens: 20, CompletionTokens: 10, Cost: 30, Requests: 2},
			{Group: teamB, PromptTokens: 10, CompletionTokens: 5, Cost: 5, Requests: 1},
		},
		usage.ByModel: {
			{Group: "flash", PromptTokens: 20, CompletionTokens: 10, Cost: 15, Requests: 2},
			{Group: "pro", PromptTokens: 10, CompletionTokens: 5, Cost: 20, Requests: 1},
		},
		usage.ByDay: {
			{Group: "2026-12-01", PromptTokens: 10, CompletionTokens: 5, Cost: 10, Requests: 1},
			{Group: "2026-12-02", PromptTokens: 20, CompletionTokens: 10, Cost: 25, Requests: 2},
		},
	}
	for group, want := range tests {
		totals, err := ledger.Report(t.Context(), period, group)
		require.NoError(t, err, group)
		assert.Equal(t, want, totals, group)
	}

	empty, err := usage.NewPeriod(first.AddDate(1, 0, 0), first.AddDate(1, 0, 0))
	require.NoError(t, err)
	totals, err := ledger.Report(t.Context(), empty, usage.ByTeam)
	require.NoError(t, err)
	assert.Empty(t, totals)
	assert.NotNil(t, totals, "an empty report is an empty list")
}

func TestLedger_ReportInvalidGroupBy(t *testing.T) {
	t.Parallel()
	ledger := NewLedger(newPool(t), time.Now)
	_, err := ledger.Report(t.Context(), usage.MonthOf(testNow), "key")
	require.ErrorIs(t, err, usage.ErrInvalidGroupBy)
}

func TestLedger_KeysLastUsed(t *testing.T) {
	t.Parallel()
	ledger := NewLedger(newPool(t), time.Now)
	team, older, newer := uuid.NewString(), uuid.NewString(), uuid.NewString()
	record(t, ledger,
		usageEvent(team, older, "flash", testNow.Add(-time.Hour), 1),
		usageEvent(team, newer, "flash", testNow, 1),
		usageEvent(team, older, "flash", testNow.Add(-2*time.Hour), 1), // delivered late
	)

	activities, err := ledger.KeysLastUsed(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []usage.KeyActivity{
		{KeyID: newer, TeamID: team, LastUsedAt: testNow},
		{KeyID: older, TeamID: team, LastUsedAt: testNow.Add(-time.Hour)},
	}, activities, "most recent first; a late event never moves the time back")
}

func TestLedger_PruneDeletesOnlyOldRawEvents(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	ledger := NewLedger(pool, time.Now)
	team, key := uuid.NewString(), uuid.NewString()
	cutoff := testNow.AddDate(0, 0, -90)
	for i := range 5 {
		record(t, ledger, usageEvent(team, key, "flash", cutoff.Add(-time.Duration(i+1)*time.Hour), 10))
	}
	record(t, ledger, usageEvent(team, key, "flash", cutoff, 7)) // exactly at the cutoff: kept
	totalsBefore := count(t, pool, "SELECT sum(cost_micros) FROM daily_spend_totals")

	deleted, ran, err := ledger.Prune(t.Context(), cutoff, 2) // batches of 2: three rounds
	require.NoError(t, err)
	assert.True(t, ran)
	assert.Equal(t, int64(5), deleted)
	assert.Equal(t, 1, count(t, pool, "SELECT count(*) FROM usage_events"))
	assert.Equal(t, totalsBefore, count(t, pool, "SELECT sum(cost_micros) FROM daily_spend_totals"),
		"totals are kept")
	assert.Equal(t, 1, count(t, pool, "SELECT count(*) FROM key_activities"))

	deleted, ran, err = ledger.Prune(t.Context(), cutoff, 2)
	require.NoError(t, err)
	assert.True(t, ran)
	assert.Zero(t, deleted, "nothing left to delete")
}

func TestLedger_PruneSkipsWhileAnotherReplicaPrunes(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	ledger := NewLedger(pool, time.Now)
	record(t, ledger, usageEvent(uuid.NewString(), uuid.NewString(), "flash", testNow.AddDate(-1, 0, 0), 1))

	other, err := pool.Acquire(t.Context()) // another replica's session
	require.NoError(t, err)
	defer other.Release()
	var locked bool
	require.NoError(t, other.QueryRow(t.Context(),
		"SELECT pg_try_advisory_lock(hashtext('switchyard.ledger.retention'))").Scan(&locked))
	require.True(t, locked)

	deleted, ran, err := ledger.Prune(t.Context(), testNow, 100)
	require.NoError(t, err)
	assert.False(t, ran, "skipped while the lock is held")
	assert.Zero(t, deleted)

	_, err = other.Exec(t.Context(), "SELECT pg_advisory_unlock(hashtext('switchyard.ledger.retention'))")
	require.NoError(t, err)
	deleted, ran, err = ledger.Prune(t.Context(), testNow, 100)
	require.NoError(t, err)
	assert.True(t, ran)
	assert.Equal(t, int64(1), deleted)

	_, ran, err = ledger.Prune(t.Context(), testNow, 100)
	require.NoError(t, err)
	assert.True(t, ran, "the lock was released after the last prune")
}
