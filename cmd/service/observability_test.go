//go:build e2e

package main_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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
