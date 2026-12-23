//go:build e2e

package main_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	main "github.com/hammadallauddin/switchyard/cmd/service"
)

// otlpRecorder stands in for Tempo and Loki: it records the paths OTLP
// exporters post to.
type otlpRecorder struct {
	mu    sync.Mutex
	paths map[string]int
}

func (o *otlpRecorder) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	o.mu.Lock()
	o.paths[r.URL.Path]++
	o.mu.Unlock()
}

func (o *otlpRecorder) posts(path string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.paths[path]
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

func TestE2E_LogsAreSentOverOTLP(t *testing.T) {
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
	cancel()
	require.NoError(t, <-done)

	assert.Positive(t, recorder.posts("/otlp/v1/logs"), "the log lines were sent, flushed at shutdown")
}

func TestE2E_ACallShowsUpInTheMetrics(t *testing.T) {
	t.Parallel()
	require.Equal(t, http.StatusOK, callGateway(t, `{"messages":[{"role":"user","content":"hi"}]}`).code)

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
	ledgered := regexp.MustCompile(`switchyard_ledger_events_total\{result="inserted"\} [1-9]`)
	require.Eventually(t, func() bool {
		return ledgered.MatchString(do(t, http.MethodGet, serviceURL+"/metrics", "").body)
	}, ledgerWait, tick, "the call reaches the ledger, and is counted there")
}
