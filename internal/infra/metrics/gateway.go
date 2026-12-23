// Package metrics turns what the service observes into Prometheus metrics.
// The app and rest packages declare small observer interfaces; the types
// here implement them, so nothing outside this package imports Prometheus
// collectors.
package metrics

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"

	"github.com/hammadallauddin/switchyard/internal/app/completion"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/app/spending"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
)

// namespace prefixes every metric name.
const namespace = "switchyard"

// Label values.
const (
	outcomeOK    = "ok"
	outcomeError = "error"
	reasonOver   = "exceeded"
	reasonDown   = "unavailable"
)

// latencyBuckets span a probe (milliseconds) to a long LLM answer (minutes).
func latencyBuckets() []float64 {
	return []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120}
}

// overheadBuckets are fine around the 10ms SLO threshold.
func overheadBuckets() []float64 {
	return []float64{0.0005, 0.001, 0.0025, 0.005, 0.0075, 0.01, 0.025, 0.05, 0.1}
}

// Gateway holds the HTTP and gateway metrics. It is the request and gateway
// observer of the rest package and the completion service's observer.
type Gateway struct {
	httpRequests  *prometheus.CounterVec   // route, method, status
	httpDuration  *prometheus.HistogramVec // route, method
	inflight      prometheus.Gauge
	overhead      prometheus.Observer
	requests      *prometheus.CounterVec   // team, provider, model, status
	duration      *prometheus.HistogramVec // provider
	tokens        *prometheus.CounterVec   // team, provider, direction
	cost          *prometheus.CounterVec   // team, provider
	attempts      *prometheus.CounterVec   // provider, outcome
	fallbacks     *prometheus.CounterVec   // from, to
	rateLimited   *prometheus.CounterVec   // team
	limiterErrors prometheus.Counter
	budgetRefused *prometheus.CounterVec // team, reason
	budgetUse     *budgetUse
}

// NewGateway registers the gateway's metrics with registry.
func NewGateway(registry prometheus.Registerer) *Gateway {
	factory := factory{registry}
	use := &budgetUse{
		desc: prometheus.NewDesc(namespace+"_budget_used_ratio", budgetUseHelp, []string{"team"}, nil),
		now:  time.Now, teams: map[string]monthShare{},
	}
	registry.MustRegister(use)
	return &Gateway{
		budgetUse: use,
		httpRequests: factory.counter("http_requests_total", "HTTP requests, by route pattern, method and status.",
			"route", "method", "status"),
		httpDuration: factory.histogram("http_request_duration_seconds",
			"HTTP request duration, by route pattern and method.", latencyBuckets(), "route", "method"),
		inflight: factory.gauge("inflight_requests", "HTTP requests being served."),
		overhead: factory.histogram("gateway_overhead_seconds",
			"Time a served chat request spent outside the router: key check, rate limit, budget, encoding.",
			overheadBuckets()).WithLabelValues(),
		requests: factory.counter("requests_total", "Routed chat calls, by team, the provider and model that "+
			"served them (empty when none did) and status.", "team", "provider", "model", "status"),
		duration: factory.histogram("request_duration_seconds", "Routed chat call duration, by serving provider.",
			latencyBuckets(), "provider"),
		tokens: factory.counter("tokens_total", "Tokens used, by team, provider and direction "+
			"(input, output, reasoning).", "team", "provider", "direction"),
		cost: factory.counter("cost_micros_total", "Spend in micro-dollars, by team and provider.", "team", "provider"),
		attempts: factory.counter("provider_attempts_total", "Calls to provider instances, by outcome (ok, error).",
			"provider", "outcome"),
		fallbacks: factory.counter("fallbacks_total", "Moves along the model chain from one provider instance to "+
			"the next.", "from", "to"),
		rateLimited: factory.counter("ratelimit_rejections_total", "Requests refused by the team's rate limit.", "team"),
		limiterErrors: factory.counter("ratelimit_errors_total", "Requests let through because the rate limiter "+
			"failed.").WithLabelValues(),
		budgetRefused: factory.counter("budget_rejections_total", "Calls refused by the team's budget, by reason "+
			"(exceeded, unavailable).", "team", "reason"),
	}
}

// RequestStarted counts a request in flight.
func (g *Gateway) RequestStarted(context.Context) { g.inflight.Inc() }

// RequestFinished counts a request and its duration, with the trace ID as
// an exemplar.
func (g *Gateway) RequestFinished(ctx context.Context, route, method string, status int, elapsed time.Duration) {
	g.inflight.Dec()
	g.httpRequests.WithLabelValues(route, method, strconv.Itoa(status)).Inc()
	observe(ctx, g.httpDuration.WithLabelValues(route, method), elapsed)
}

// Overhead records a served chat request's time outside the router.
func (g *Gateway) Overhead(ctx context.Context, overhead time.Duration) {
	observe(ctx, g.overhead, max(0, overhead))
}

// RateLimited counts a request the team's rate limit refused.
func (g *Gateway) RateLimited(_ context.Context, team string) {
	g.rateLimited.WithLabelValues(team).Inc()
}

// RateLimiterFailed counts a request let through because the limiter failed.
func (g *Gateway) RateLimiterFailed(context.Context) { g.limiterErrors.Inc() }

// CallFinished counts a routed call: its status, tokens, cost, the
// attempts it took and the fallbacks between them.
func (g *Gateway) CallFinished(ctx context.Context, call completion.Finished) {
	event := call.Event
	g.requests.WithLabelValues(call.Team, event.Provider, event.Model, strconv.Itoa(event.Status)).Inc()
	observe(ctx, g.duration.WithLabelValues(event.Provider), event.Latency)
	if event.Provider != "" {
		for direction, count := range map[string]int{
			"input": event.PromptTokens, "output": event.CompletionTokens, "reasoning": event.ReasoningTokens,
		} {
			if count > 0 {
				g.tokens.WithLabelValues(call.Team, event.Provider, direction).Add(float64(count))
			}
		}
		g.cost.WithLabelValues(call.Team, event.Provider).Add(float64(event.Cost))
	}
	g.countAttempts(call.Attempts)
}

// BudgetUsed records the share of team's monthly budget spent or reserved.
func (g *Gateway) BudgetUsed(_ context.Context, team string, spent, limit budget.Micros) {
	g.budgetUse.set(team, spent, limit)
}

// BudgetRefused counts a call the team's budget refused.
func (g *Gateway) BudgetRefused(_ context.Context, team string, err error) {
	reason := reasonDown
	if errors.Is(err, spending.ErrBudgetExceeded) {
		reason = reasonOver
	}
	g.budgetRefused.WithLabelValues(team, reason).Inc()
}

// countAttempts counts each provider attempt and each move to another
// provider instance.
func (g *Gateway) countAttempts(attempts []routing.Attempt) {
	previous := ""
	for _, attempt := range attempts {
		if attempt.Provider == "" {
			continue // the route failed before naming a provider
		}
		outcome := outcomeOK
		if attempt.Err != nil {
			outcome = outcomeError
		}
		g.attempts.WithLabelValues(attempt.Provider, outcome).Inc()
		if previous != "" && previous != attempt.Provider {
			g.fallbacks.WithLabelValues(previous, attempt.Provider).Inc()
		}
		previous = attempt.Provider
	}
}

// GatewayState reads the gateway's state at scrape time. A nil function
// leaves its metric out (the control plane is off).
type GatewayState struct {
	Breakers         func() map[string]routing.State
	BudgetDegraded   func() bool
	SnapshotLoadedAt func() (time.Time, bool)
	ActiveKeys       func() int
	UsageDropped     func() int64
	Now              func() time.Time
}

// RegisterGatewayState registers the metrics read from state at scrape
// time: breaker states, budget degraded mode, the key snapshot's age and
// the dropped usage events.
func RegisterGatewayState(registry prometheus.Registerer, state GatewayState) {
	if state.Breakers != nil {
		registry.MustRegister(&breakerCollector{
			desc: prometheus.NewDesc(namespace+"_breaker_state",
				"Each provider instance's circuit breaker: 0 closed, 1 open, 2 half-open.", []string{"provider"}, nil),
			states: state.Breakers,
		})
	}
	if state.BudgetDegraded != nil {
		registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: "budget_degraded",
			Help: "1 while the budget store is down and this replica spends from its local share.",
		}, func() float64 { return boolValue(state.BudgetDegraded()) }))
	}
	if state.SnapshotLoadedAt != nil {
		registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: "policy_snapshot_age_seconds",
			Help: "Age of the gateway's key snapshot; 0 before the first load.",
		}, func() float64 {
			loadedAt, ok := state.SnapshotLoadedAt()
			if !ok {
				return 0
			}
			return state.Now().Sub(loadedAt).Seconds()
		}))
	}
	if state.ActiveKeys != nil {
		registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: "policy_active_keys", Help: "Active team API keys in the gateway's snapshot.",
		}, func() float64 { return float64(state.ActiveKeys()) }))
	}
	if state.UsageDropped != nil {
		registry.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{
			Namespace: namespace, Name: "usage_events_dropped_total",
			Help: "Usage events dropped because the publish buffer was full.",
		}, func() float64 { return float64(state.UsageDropped()) }))
	}
}

// breakerCollector reports each breaker's state when scraped.
type breakerCollector struct {
	desc   *prometheus.Desc
	states func() map[string]routing.State
}

func (b *breakerCollector) Describe(descs chan<- *prometheus.Desc) { descs <- b.desc }

func (b *breakerCollector) Collect(metrics chan<- prometheus.Metric) {
	for provider, state := range b.states() {
		metrics <- prometheus.MustNewConstMetric(b.desc, prometheus.GaugeValue, float64(state), provider)
	}
}

// budgetUseHelp describes switchyard_budget_used_ratio.
const budgetUseHelp = "Share of each team's monthly budget spent or reserved this month, " +
	"as this replica last saw it at a reservation."

// budgetUse reports each team's budget share for the current month only:
// a share seen last month is dropped at the first scrape of the new one,
// so it cannot hold an alert open after the budget resets.
type budgetUse struct {
	desc  *prometheus.Desc
	now   func() time.Time
	mu    sync.Mutex
	teams map[string]monthShare
}

// monthShare is a team's budget share and the month (UTC, like the spend
// counters) it was seen in.
type monthShare struct {
	month string
	share float64
}

func (b *budgetUse) Describe(descs chan<- *prometheus.Desc) { descs <- b.desc }

func (b *budgetUse) Collect(metrics chan<- prometheus.Metric) {
	b.mu.Lock()
	defer b.mu.Unlock()
	month := b.month()
	for team, seen := range b.teams {
		if seen.month != month {
			delete(b.teams, team)
			continue
		}
		metrics <- prometheus.MustNewConstMetric(b.desc, prometheus.GaugeValue, seen.share, team)
	}
}

func (b *budgetUse) set(team string, spent, limit budget.Micros) {
	if limit <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.teams[team] = monthShare{month: b.month(), share: float64(spent) / float64(limit)}
}

func (b *budgetUse) month() string { return b.now().UTC().Format("2006-01") }

// observe records d in seconds, with the trace ID of ctx's span as the
// exemplar when there is one.
func observe(ctx context.Context, observer prometheus.Observer, elapsed time.Duration) {
	span := trace.SpanContextFromContext(ctx)
	if exemplars, ok := observer.(prometheus.ExemplarObserver); ok && span.IsValid() {
		exemplars.ObserveWithExemplar(elapsed.Seconds(), prometheus.Labels{"trace_id": span.TraceID().String()})
		return
	}
	observer.Observe(elapsed.Seconds())
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// factory builds metrics in the namespace and registers them.
type factory struct{ registry prometheus.Registerer }

func (f factory) counter(name, help string, labels ...string) *prometheus.CounterVec {
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help}, labels)
	f.registry.MustRegister(counter)
	return counter
}

func (f factory) gauge(name, help string) prometheus.Gauge {
	gauge := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: namespace, Name: name, Help: help})
	f.registry.MustRegister(gauge)
	return gauge
}

func (f factory) histogram(name, help string, buckets []float64, labels ...string) *prometheus.HistogramVec {
	histogram := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: name, Help: help, Buckets: buckets,
	}, labels)
	f.registry.MustRegister(histogram)
	return histogram
}
