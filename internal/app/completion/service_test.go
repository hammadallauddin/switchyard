package completion

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/access"
	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/app/spending"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

const waitFor = 2 * time.Second

var errUpstream = errors.New("upstream down")

// eventID names every usage event the tests publish.
func eventID() string { return "event-1" }

// A route of two entries; the second is pricier, so it sets the estimate.
func testRoute() policy.Route {
	return policy.Route{Alias: "model", AttemptTimeout: time.Second, Entries: []policy.Entry{
		{Provider: "primary", Model: "flash", MaxOutputTokens: 100, Price: price(1, 2)},
		{Provider: "secondary", Model: "pro", MaxOutputTokens: 100, Price: price(1, 4)},
	}}
}

// price is a price in whole dollars per million tokens.
func price(input, output budget.Micros) budget.Price {
	return budget.Price{InputPer1M: input * budget.MicrosPerUSD, OutputPer1M: output * budget.MicrosPerUSD}
}

func testCall() Call {
	return Call{
		Caller:    &access.Caller{KeyID: "key-1", Team: access.Team{ID: "team-1", Slug: "support", BudgetMicros: 1_000_000}},
		RequestID: "req-1",
		Request:   chat.Request{Messages: []chat.Message{{Role: chat.RoleUser, Content: "12345678"}}}, // 10 tokens
	}
}

// fakeRouter answers with the configured result, stream or error.
type fakeRouter struct {
	result routing.Result
	stream routing.Stream
	err    error
}

func (f *fakeRouter) Chat(context.Context, policy.Route, chat.Request) (routing.Result, error) {
	return f.result, f.err
}

func (f *fakeRouter) Stream(context.Context, policy.Route, chat.Request) (routing.Stream, error) {
	return f.stream, f.err
}

// ledger is the budget store and the usage feed, in memory.
type ledger struct {
	mu        sync.Mutex
	reserved  []budget.Micros // amounts asked for
	committed []budget.Micros // actual costs
	events    []usage.Event
	deny      error
	finished  []Finished      // what the observer was told
	refused   []string        // teams whose budget refused a call
	used      []budget.Micros // month totals reported, against usedOf
	usedOf    budget.Micros   // the limit they were reported against
}

func (l *ledger) CallFinished(_ context.Context, call Finished) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.finished = append(l.finished, call)
}

func (l *ledger) BudgetRefused(_ context.Context, team string, _ error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refused = append(l.refused, team)
}

func (l *ledger) BudgetUsed(_ context.Context, _ string, spent, limit budget.Micros) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.used, l.usedOf = append(l.used, spent), limit
}

func (l *ledger) Reserve(
	_ context.Context, _ string, amount, _ budget.Micros,
) (spending.ReserveOutcome, budget.Micros, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deny != nil {
		return spending.Denied, 0, nil
	}
	l.reserved = append(l.reserved, amount)
	return spending.Reserved, amount, nil
}

func (l *ledger) Seed(context.Context, string, budget.Micros) error { return nil }

func (l *ledger) Add(_ context.Context, _ string, delta budget.Micros) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.committed = append(l.committed, l.reserved[len(l.committed)]+delta)
	return nil
}

func (l *ledger) Publish(_ context.Context, event usage.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *ledger) observed() ([]Finished, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Finished(nil), l.finished...), append([]string(nil), l.refused...)
}

func (l *ledger) tracker() *spending.Tracker {
	return spending.NewTracker(l, spentSoFar(0), spending.Options{}, slog.New(slog.DiscardHandler))
}

func (l *ledger) snapshot() ([]budget.Micros, []usage.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]budget.Micros(nil), l.committed...), append([]usage.Event(nil), l.events...)
}

type spentSoFar budget.Micros

func (s spentSoFar) MonthToDate(context.Context, string, time.Time) (budget.Micros, error) {
	return budget.Micros(s), nil
}

func newService(router *fakeRouter, books *ledger) *Service {
	return New(router, testRoute(), Deps{
		Budget: books.tracker(), Usage: books, Observer: books, Now: time.Now, NewID: eventID,
	})
}

func TestChat_ReservesTheCostliestEntryAndCommitsTheActualCostOnce(t *testing.T) {
	t.Parallel()
	books := &ledger{}
	router := &fakeRouter{result: routing.Result{
		Provider: "primary", Model: "flash", Attempts: []routing.Attempt{{}, {}},
		Response: chat.Response{Usage: chat.Usage{PromptTokens: 10, CompletionTokens: 20, ReasoningTokens: 5}},
	}}
	_, err := newService(router, books).Chat(t.Context(), testCall())
	require.NoError(t, err)

	assert.Equal(t, []budget.Micros{10 + 100*4}, books.reserved, "the pro entry at its full output limit")
	committed, events := books.snapshot()
	assert.Equal(t, []budget.Micros{10 + 20*2}, committed, "flash answered: its price, the real tokens")
	require.Len(t, events, 1)
	event := events[0]
	assert.Equal(t, "event-1", event.ID)
	assert.Equal(t, "req-1", event.RequestID)
	assert.Equal(t, "team-1", event.TeamID)
	assert.Equal(t, "key-1", event.KeyID)
	assert.Equal(t, "flash", event.Model)
	assert.Equal(t, budget.Micros(50), event.Cost)
	assert.Equal(t, 200, event.Status)
	assert.Equal(t, 1, event.FallbackCount)
	assert.Equal(t, 5, event.ReasoningTokens)
	assert.False(t, event.Streamed)
}

func TestChat_BudgetExceeded(t *testing.T) {
	t.Parallel()
	books := &ledger{deny: spending.ErrBudgetExceeded}
	router := &fakeRouter{}
	_, err := newService(router, books).Chat(t.Context(), testCall())
	require.ErrorIs(t, err, spending.ErrBudgetExceeded)
	_, events := books.snapshot()
	assert.Empty(t, events, "nothing was called, nothing to record")
	finished, refused := books.observed()
	assert.Empty(t, finished)
	assert.Equal(t, []string{"support"}, refused, "the observer hears of the refusal, by team slug")
}

func TestChat_TellsTheObserverHowTheCallEnded(t *testing.T) {
	t.Parallel()
	books := &ledger{}
	attempts := []routing.Attempt{{Provider: "primary", Status: 503}, {Provider: "secondary", Status: 200}}
	router := &fakeRouter{result: routing.Result{Provider: "secondary", Model: "pro", Attempts: attempts}}
	_, err := newService(router, books).Chat(t.Context(), testCall())
	require.NoError(t, err)

	finished, refused := books.observed()
	assert.Empty(t, refused)
	require.Len(t, finished, 1)
	assert.Equal(t, "support", finished[0].Team)
	assert.Equal(t, attempts, finished[0].Attempts)
	assert.Equal(t, 200, finished[0].Event.Status)
	assert.Equal(t, 1, finished[0].Event.FallbackCount)
	books.mu.Lock()
	defer books.mu.Unlock()
	assert.Equal(t, books.reserved, books.used, "the month total the store reported at the reservation")
	assert.Equal(t, budget.Micros(testCall().Caller.Team.BudgetMicros), books.usedOf)
}

func TestChat_ReleasesOnUpstreamFailure(t *testing.T) {
	t.Parallel()
	books := &ledger{}
	exhausted := &routing.ExhaustedError{Attempts: []routing.Attempt{{}, {}, {}}}
	_, err := newService(&fakeRouter{err: exhausted}, books).Chat(t.Context(), testCall())
	require.ErrorIs(t, err, exhausted)
	committed, events := books.snapshot()
	assert.Equal(t, []budget.Micros{0}, committed, "the reservation is given back")
	require.Len(t, events, 1)
	assert.Equal(t, 502, events[0].Status)
	assert.Equal(t, 2, events[0].FallbackCount)
	assert.Zero(t, events[0].Cost)
}

func TestChat_RecordsTheStatusAFailureGivesTheClient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		cancelled bool // the client went away before the route ended
		err       error
		want      int
	}{
		{"every entry failed", false, &routing.ExhaustedError{Attempts: []routing.Attempt{{}}}, 502},
		{"the provider refused", false, &provider.Error{Provider: "primary", Status: 400}, 502},
		{"the client went away", true, context.Canceled, 499},
		{"anything else", false, errUpstream, 500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			if tt.cancelled {
				cancel()
			}
			defer cancel()
			books := &ledger{}
			_, err := newService(&fakeRouter{err: tt.err}, books).Chat(ctx, testCall())
			require.ErrorIs(t, err, tt.err)
			_, events := books.snapshot()
			require.Len(t, events, 1)
			assert.Equal(t, tt.want, events[0].Status)
			assert.Zero(t, events[0].FallbackCount, "one attempt, no fallback")
		})
	}
}

func TestChat_WithoutACallerJustRoutes(t *testing.T) {
	t.Parallel()
	router := &fakeRouter{result: routing.Result{Provider: "primary"}}
	service := New(router, testRoute(), Deps{Now: time.Now, NewID: eventID})
	result, err := service.Chat(t.Context(), Call{Request: testCall().Request})
	require.NoError(t, err)
	assert.Equal(t, "primary", result.Provider)

	service = New(&fakeRouter{err: errUpstream}, testRoute(), Deps{Now: time.Now, NewID: eventID})
	_, err = service.Stream(t.Context(), Call{})
	require.ErrorIs(t, err, errUpstream)
}

// chunks returns a stream that sends sent, then closes.
func chunks(sent ...chat.Chunk) routing.Stream {
	source := make(chan chat.Chunk)
	go func() {
		defer close(source)
		for _, chunk := range sent {
			source <- chunk
		}
	}()
	return routing.Stream{Chunks: source, Provider: "primary", Model: "flash", Attempts: []routing.Attempt{{}}}
}

// eventually waits until the ledger has an event.
func eventually(t *testing.T, books *ledger) ([]budget.Micros, usage.Event) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, events := books.snapshot()
		return len(events) == 1
	}, waitFor, time.Millisecond)
	committed, events := books.snapshot()
	return committed, events[0]
}

func TestStream_CommitsTheReportedUsageAtTheEnd(t *testing.T) {
	t.Parallel()
	books := &ledger{}
	router := &fakeRouter{stream: chunks(
		chat.Chunk{Delta: "hello "},
		chat.Chunk{Delta: "world", FinishReason: chat.FinishStop, Usage: &chat.Usage{PromptTokens: 10, CompletionTokens: 3}},
	)}
	stream, err := newService(router, books).Stream(t.Context(), testCall())
	require.NoError(t, err)
	var text strings.Builder
	for chunk := range stream.Chunks {
		text.WriteString(chunk.Delta)
	}
	assert.Equal(t, "hello world", text.String())

	committed, event := eventually(t, books)
	assert.Equal(t, []budget.Micros{10 + 3*2}, committed)
	assert.True(t, event.Streamed)
	assert.False(t, event.UsageEstimated)
	assert.Equal(t, 200, event.Status)
}

func TestStream_ABrokenStreamChargesTheEstimate(t *testing.T) {
	t.Parallel()
	books := &ledger{}
	router := &fakeRouter{stream: chunks(chat.Chunk{Delta: "12345678"}, chat.Chunk{Err: errUpstream})}
	stream, err := newService(router, books).Stream(t.Context(), testCall())
	require.NoError(t, err)
	for range stream.Chunks {
		// read the stream to its end
	}
	committed, event := eventually(t, books)
	assert.True(t, event.UsageEstimated)
	assert.Equal(t, 2, event.CompletionTokens, "8 characters delivered")
	assert.Equal(t, []budget.Micros{10 + 2*2}, committed)
}

func TestStream_DisconnectChargesOnce(t *testing.T) {
	t.Parallel()
	books := &ledger{}
	source := make(chan chat.Chunk)
	router := &fakeRouter{stream: routing.Stream{Chunks: source, Provider: "primary", Model: "flash"}}
	ctx, cancel := context.WithCancel(t.Context())
	stream, err := newService(router, books).Stream(ctx, testCall())
	require.NoError(t, err)

	source <- chat.Chunk{Delta: "1234"}
	<-stream.Chunks // the client reads one chunk, then leaves
	cancel()
	source <- chat.Chunk{Delta: "5678"} // the upstream had more; nobody reads it
	close(source)                       // the router stops the upstream call

	committed, event := eventually(t, books)
	assert.Equal(t, 499, event.Status)
	assert.True(t, event.UsageEstimated)
	assert.Equal(t, 1, event.CompletionTokens, "only the delivered 4 characters")
	assert.Equal(t, []budget.Micros{10 + 1*2}, committed)
}

func TestStream_ReleasesWhenNoEntryStarts(t *testing.T) {
	t.Parallel()
	books := &ledger{}
	_, err := newService(&fakeRouter{err: &routing.ExhaustedError{}}, books).Stream(t.Context(), testCall())
	require.Error(t, err)
	committed, events := books.snapshot()
	assert.Equal(t, []budget.Micros{0}, committed)
	require.Len(t, events, 1)
	assert.True(t, events[0].Streamed)
}
