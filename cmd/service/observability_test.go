//go:build e2e

package main_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	collectortracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	main "github.com/hammadallauddin/switchyard/cmd/service"
)

// otlpRecorder stands in for Tempo and Loki: it records the paths OTLP
// exporters post to, and decodes the spans.
type otlpRecorder struct {
	mu    sync.Mutex
	paths map[string]int
	spans []*tracepb.Span
}

func (o *otlpRecorder) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var export collectortracepb.ExportTraceServiceRequest
	traces := r.URL.Path == "/v1/traces" && proto.Unmarshal(body, &export) == nil
	o.mu.Lock()
	defer o.mu.Unlock()
	o.paths[r.URL.Path]++
	if traces {
		for _, resource := range export.GetResourceSpans() {
			for _, scope := range resource.GetScopeSpans() {
				o.spans = append(o.spans, scope.GetSpans()...)
			}
		}
	}
}

func (o *otlpRecorder) posts(path string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.paths[path]
}

// span returns the first recorded span whose name starts with prefix, or nil.
func (o *otlpRecorder) span(prefix string) *tracepb.Span {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, span := range o.spans {
		if strings.HasPrefix(span.GetName(), prefix) {
			return span
		}
	}
	return nil
}

func TestE2E_MetricsOnTheAPIPortAndTheProfilerOnTheDebugPort(t *testing.T) {
	t.Parallel()
	port, debugPort := freePort(t), freePort(t)
	config := gatewayConfig(port, [2]string{"gemini-primary", startMock(t)}) + "  debug_port: " + debugPort + "\n"
	baseURL := startService(t, port, writeConfig(t, config), fakeKeys, io.Discard)

	metrics := do(t, http.MethodGet, baseURL+"/metrics", "")
	assert.Equal(t, http.StatusOK, metrics.code)
	assert.Contains(t, metrics.body, "go_goroutines")

	profiler := do(t, http.MethodGet, "http://127.0.0.1:"+debugPort+"/debug/pprof/", "")
	assert.Equal(t, http.StatusOK, profiler.code)
	assert.Equal(t, http.StatusNotFound, do(t, http.MethodGet, baseURL+"/debug/pprof/", "").code,
		"the profiler is never on the API port")
}

func TestE2E_TracesAndLogsAreSentOverOTLP(t *testing.T) {
	t.Parallel()
	recorder := &otlpRecorder{paths: map[string]int{}}
	collector := httptest.NewServer(recorder)
	t.Cleanup(collector.Close)
	port := freePort(t)
	config := gatewayConfig(port, [2]string{"gemini-primary", startMock(t)}) +
		"telemetry:\n  traces_url: " + collector.URL + "/v1/traces\n  logs_url: " + collector.URL + "/otlp/v1/logs\n"
	args := []string{"-config", writeConfig(t, config)}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, io.Discard, args, fakeKeys) }()
	baseURL := "http://127.0.0.1:" + port
	require.NoError(t, waitHealthy(baseURL, done))
	require.Equal(t, http.StatusOK,
		do(t, http.MethodPost, baseURL+"/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`).code)
	cancel()
	require.NoError(t, <-done)

	assert.Positive(t, recorder.posts("/otlp/v1/logs"), "the log lines were sent, flushed at shutdown")
	request := recorder.span("POST /v1/chat/completions")
	require.NotNil(t, request, "the request's server span was sent")
	assert.Equal(t, tracepb.Span_SPAN_KIND_SERVER, request.GetKind())
	attempt := recorder.span("chat ")
	require.NotNil(t, attempt, "the provider attempt's span was sent")
	assert.Equal(t, request.GetTraceId(), attempt.GetTraceId())
	assert.Equal(t, request.GetSpanId(), attempt.GetParentSpanId(), "the attempt is the request's child")
}

func TestE2E_ACallShowsUpInTheMetrics(t *testing.T) {
	t.Parallel()
	answer := callGateway(t, `{"messages":[{"role":"user","content":"hi"}]}`)
	require.Equal(t, http.StatusOK, answer.code)

	metrics := do(t, http.MethodGet, serviceURL+"/metrics", "").body
	for _, series := range []string{
		`switchyard_requests_total\{model="[^"]+",provider="gemini-primary",status="200",team="e2e-callers"\} [1-9]`,
		`switchyard_tokens_total\{direction="input",provider="gemini-primary",team="e2e-callers"\} [1-9]`,
		`switchyard_cost_micros_total\{provider="gemini-primary",team="e2e-callers"\} `,
		`switchyard_provider_attempts_total\{outcome="ok",provider="gemini-primary"\} [1-9]`,
		`switchyard_http_requests_total\{method="POST",route="/v1/chat/completions",status="200"\} [1-9]`,
		`switchyard_gateway_overhead_seconds_count [1-9]`,
		`switchyard_breaker_state\{provider="gemini-primary"\} 0`,
		`switchyard_policy_snapshot_age_seconds [0-9]`,
		`switchyard_budget_degraded 0`,
		`switchyard_usage_events_dropped_total 0`,
		`switchyard_policy_active_keys [1-9]`,
		`switchyard_outbox_events_published_total [1-9]`,
	} {
		assert.Regexp(t, series, metrics)
	}
	// Any replica in the ledger's consumer group may store the call (the
	// scenarios start more), so the ledger is checked, not this replica's
	// counter; the counter itself is unit-tested in internal/infra/metrics.
	pool := openDatabase(t)
	require.Eventually(t, func() bool {
		var rows int
		err := pool.QueryRow(t.Context(), "SELECT count(*) FROM usage_events WHERE request_id = $1",
			answer.header.Get("X-Request-ID")).Scan(&rows)
		return err == nil && rows == 1
	}, ledgerWait, tick, "the call reaches the ledger")
}
