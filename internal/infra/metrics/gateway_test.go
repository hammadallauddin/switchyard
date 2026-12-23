package metrics

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/hammadallauddin/switchyard/internal/app/completion"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/app/spending"
	"github.com/hammadallauddin/switchyard/internal/domain/usage"
	"github.com/hammadallauddin/switchyard/internal/infra/rest"
)

// The gateway is every observer the rest and completion packages declare.
var (
	_ rest.RequestObserver = (*Gateway)(nil)
	_ rest.GatewayObserver = (*Gateway)(nil)
	_ completion.Observer  = (*Gateway)(nil)
)

func newGateway(t *testing.T) (*Gateway, *prometheus.Registry) {
	t.Helper()
	registry := prometheus.NewRegistry()
	return NewGateway(registry), registry
}

func TestMetrics_RecordsFallbackAndCost(t *testing.T) {
	t.Parallel()
	gateway, _ := newGateway(t)
	gateway.CallFinished(t.Context(), completion.Finished{
		Team: "support",
		Event: usage.Event{
			Provider: "gemini-secondary", Model: "flash-lite", Status: 200, Latency: 300 * time.Millisecond,
			PromptTokens: 10, CompletionTokens: 4, Cost: 1200,
		},
		Attempts: []routing.Attempt{
			{Provider: "gemini-primary", Err: errors.New("503")},
			{Provider: "gemini-primary", Err: errors.New("503")},
			{Provider: "gemini-secondary"},
		},
	})

	served := gateway.requests.WithLabelValues("support", "gemini-secondary", "flash-lite", "200")
	assert.InDelta(t, 1, testutil.ToFloat64(served), 0)
	assert.InDelta(t, 10, testutil.ToFloat64(gateway.tokens.WithLabelValues("support", "gemini-secondary", "input")), 0)
	assert.InDelta(t, 4, testutil.ToFloat64(gateway.tokens.WithLabelValues("support", "gemini-secondary", "output")), 0)
	assert.Equal(t, 2, testutil.CollectAndCount(gateway.tokens), "no series for directions with no tokens")
	assert.InDelta(t, 1200, testutil.ToFloat64(gateway.cost.WithLabelValues("support", "gemini-secondary")), 0)
	assert.InDelta(t, 2, testutil.ToFloat64(gateway.attempts.WithLabelValues("gemini-primary", outcomeError)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(gateway.attempts.WithLabelValues("gemini-secondary", outcomeOK)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(gateway.fallbacks.WithLabelValues("gemini-primary", "gemini-secondary")), 0,
		"a retry on the same instance is not a fallback")
}

func TestMetrics_AFailedRouteCountsItsStatusButNoSpend(t *testing.T) {
	t.Parallel()
	gateway, _ := newGateway(t)
	gateway.CallFinished(t.Context(), completion.Finished{
		Team: "support", Event: usage.Event{Status: 502}, Attempts: []routing.Attempt{{Err: errors.New("down")}},
	})
	assert.InDelta(t, 1, testutil.ToFloat64(gateway.requests.WithLabelValues("support", "", "", "502")), 0)
	assert.Zero(t, testutil.CollectAndCount(gateway.cost))
	assert.Zero(t, testutil.CollectAndCount(gateway.attempts), "an attempt without a provider is not counted")
}

func TestMetrics_CountsRefusals(t *testing.T) {
	t.Parallel()
	gateway, _ := newGateway(t)
	gateway.BudgetRefused(t.Context(), "support", spending.ErrBudgetExceeded)
	gateway.BudgetRefused(t.Context(), "support", spending.ErrBudgetUnavailable)
	gateway.RateLimited(t.Context(), "support")
	gateway.RateLimiterFailed(t.Context())

	assert.InDelta(t, 1, testutil.ToFloat64(gateway.budgetRefused.WithLabelValues("support", reasonOver)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(gateway.budgetRefused.WithLabelValues("support", reasonDown)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(gateway.rateLimited.WithLabelValues("support")), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(gateway.limiterErrors), 0)
}

func TestMetrics_HTTPRequestsWithTraceExemplars(t *testing.T) {
	t.Parallel()
	gateway, registry := newGateway(t)
	ctx, span := sdktrace.NewTracerProvider().Tracer("test").Start(t.Context(), "request")
	defer span.End()

	gateway.RequestStarted(ctx)
	assert.InDelta(t, 1, testutil.ToFloat64(gateway.inflight), 0)
	gateway.RequestFinished(ctx, "/v1/chat/completions", "POST", 200, 40*time.Millisecond)
	gateway.Overhead(ctx, 2*time.Millisecond)
	gateway.Overhead(ctx, -time.Millisecond) // clock skew never goes below zero

	assert.Zero(t, testutil.ToFloat64(gateway.inflight))
	chatRequests := gateway.httpRequests.WithLabelValues("/v1/chat/completions", "POST", "200")
	assert.InDelta(t, 1, testutil.ToFloat64(chatRequests), 0)
	families, err := registry.Gather()
	require.NoError(t, err)
	exemplar := ""
	for _, family := range families {
		if family.GetName() == "switchyard_http_request_duration_seconds" {
			for _, bucket := range family.GetMetric()[0].GetHistogram().GetBucket() {
				if bucket.GetExemplar() != nil {
					exemplar = bucket.GetExemplar().GetLabel()[0].GetValue()
				}
			}
		}
	}
	assert.Equal(t, span.SpanContext().TraceID().String(), exemplar, "a slow bucket leads to its trace")
}

func TestMetrics_BreakerStateGauge(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewRegistry()
	RegisterGatewayState(registry, GatewayState{
		Breakers: func() map[string]routing.State {
			return map[string]routing.State{"gemini-primary": routing.Open, "gemini-secondary": routing.Closed}
		},
	})
	want := `
# HELP switchyard_breaker_state Each provider instance's circuit breaker: 0 closed, 1 open, 2 half-open.
# TYPE switchyard_breaker_state gauge
switchyard_breaker_state{provider="gemini-primary"} 1
switchyard_breaker_state{provider="gemini-secondary"} 0
`
	require.NoError(t, testutil.GatherAndCompare(registry, strings.NewReader(want), "switchyard_breaker_state"))
}

func TestMetrics_BudgetDegradedGauge(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewRegistry()
	var degraded, loaded atomic.Bool
	loadedAt := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	RegisterGatewayState(registry, GatewayState{
		BudgetDegraded:   degraded.Load,
		SnapshotLoadedAt: func() (time.Time, bool) { return loadedAt, loaded.Load() },
		UsageDropped:     func() int64 { return 3 },
		ActiveKeys:       func() int { return 2 },
		Now:              func() time.Time { return loadedAt.Add(90 * time.Second) },
	})
	names := []string{
		"switchyard_budget_degraded", "switchyard_policy_snapshot_age_seconds", "switchyard_usage_events_dropped_total",
		"switchyard_policy_active_keys",
	}
	exposition := func(degraded, age string) string {
		return `
# HELP switchyard_budget_degraded 1 while the budget store is down and this replica spends from its local share.
# TYPE switchyard_budget_degraded gauge
switchyard_budget_degraded ` + degraded + `
# HELP switchyard_policy_active_keys Active team API keys in the gateway's snapshot.
# TYPE switchyard_policy_active_keys gauge
switchyard_policy_active_keys 2
# HELP switchyard_policy_snapshot_age_seconds Age of the gateway's key snapshot; 0 before the first load.
# TYPE switchyard_policy_snapshot_age_seconds gauge
switchyard_policy_snapshot_age_seconds ` + age + `
# HELP switchyard_usage_events_dropped_total Usage events dropped because the publish buffer was full.
# TYPE switchyard_usage_events_dropped_total counter
switchyard_usage_events_dropped_total 3
`
	}
	require.NoError(t, testutil.GatherAndCompare(registry, strings.NewReader(exposition("0", "0")), names...))
	degraded.Store(true)
	loaded.Store(true)
	require.NoError(t, testutil.GatherAndCompare(registry, strings.NewReader(exposition("1", "90")), names...))
}

func TestRegisterGatewayState_LeavesOutWhatIsOff(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewRegistry()
	RegisterGatewayState(registry, GatewayState{})
	families, err := registry.Gather()
	require.NoError(t, err)
	assert.Empty(t, families)
}

func TestMetrics_BudgetUseForTheCurrentMonthOnly(t *testing.T) {
	t.Parallel()
	gateway, registry := newGateway(t)
	var now atomic.Pointer[time.Time]
	december := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	now.Store(&december)
	gateway.budgetUse.now = func() time.Time { return *now.Load() }

	gateway.BudgetUsed(t.Context(), "support", 850_000, 1_000_000)
	gateway.BudgetUsed(t.Context(), "insights", 5, 0) // no budget: no share
	want := "# HELP switchyard_budget_used_ratio " + budgetUseHelp + `
# TYPE switchyard_budget_used_ratio gauge
switchyard_budget_used_ratio{team="support"} 0.85
`
	require.NoError(t, testutil.GatherAndCompare(registry, strings.NewReader(want), "switchyard_budget_used_ratio"))

	january := december.Add(2 * time.Hour)
	now.Store(&january)
	assert.Zero(t, testutil.CollectAndCount(gateway.budgetUse), "the budget reset with the month")
}
