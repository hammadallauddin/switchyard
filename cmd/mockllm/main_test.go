//go:build e2e

// Package main_test runs the mockllm binary's Run end to end: config
// loading, the mock APIs, the fault API, health checks and clean shutdown.
package main_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	main "github.com/hammadallauddin/switchyard/cmd/mockllm"
)

const (
	waitFor = 5 * time.Second
	tick    = 20 * time.Millisecond
)

// freeAddr returns a localhost address with a port nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	return addr
}

// writeConfig writes a config file and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "configuration-test.yml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func quietLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func noEnv(string) string { return "" }

// startMockllm runs the service until the test ends and returns its URL.
func startMockllm(t *testing.T) string {
	t.Helper()
	addr := freeAddr(t)
	path := writeConfig(t, "listen: "+addr+"\nreply: pong from e2e\ndrain_timeout: 1s\n")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, quietLogger(), []string{"-config", path}, noEnv) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err, "Run returns nil after a clean shutdown")
		case <-time.After(waitFor):
			t.Error("Run did not stop after cancel")
		}
	})
	baseURL := "http://" + addr
	require.Eventually(t, func() bool {
		response, err := http.Get(baseURL + "/healthz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}, waitFor, tick)
	return baseURL
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(content)
}

func TestE2E_ServesTheMockAPIs(t *testing.T) {
	t.Parallel()
	baseURL := startMockllm(t)

	status, body := post(t, baseURL+"/v1beta/models/gemini-3.6-flash:generateContent",
		`{"contents": [{"role": "user", "parts": [{"text": "ping"}]}]}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "pong from e2e")

	status, body = post(t, baseURL+"/v1/chat/completions",
		`{"model": "llama3.2", "messages": [{"role": "user", "content": "ping"}]}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "pong from e2e")

	response, err := http.Get(baseURL + "/readyz")
	require.NoError(t, err)
	_ = response.Body.Close()
	assert.Equal(t, http.StatusOK, response.StatusCode)
}

func TestE2E_InjectsFaults(t *testing.T) {
	t.Parallel()
	baseURL := startMockllm(t)

	status, _ := post(t, baseURL+"/_mock/faults", `{"match": "llama3.2", "status": 503, "times": 1}`)
	require.Equal(t, http.StatusNoContent, status)

	status, _ = post(t, baseURL+"/v1/chat/completions", `{"model": "llama3.2", "messages": []}`)
	assert.Equal(t, http.StatusServiceUnavailable, status)
	status, _ = post(t, baseURL+"/v1/chat/completions", `{"model": "llama3.2", "messages": []}`)
	assert.Equal(t, http.StatusOK, status, "the fault was used up")
}

func TestE2E_RejectsBadConfig(t *testing.T) {
	t.Parallel()
	configFile := func(content string) []string { return []string{"-config", writeConfig(t, content)} }
	tests := map[string]struct {
		args    []string
		wantErr string
	}{
		"missing file":    {args: []string{"-config", filepath.Join(t.TempDir(), "absent.yml")}, wantErr: "read config"},
		"unknown key":     {args: configFile("listen: :0\nlisten_addr: x\n"), wantErr: "listen_addr"},
		"every failure":   {args: configFile("chunk_delay: -1s\ndrain_timeout: -1s\n"), wantErr: "drain_timeout"},
		"unknown flag":    {args: []string{"-port", "80"}, wantErr: "parse flags"},
		"stray argument":  {args: append(configFile("listen: :0\n"), "extra"), wantErr: "unexpected arguments"},
		"profile default": {args: nil, wantErr: "configuration-local.yml"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := main.Run(t.Context(), quietLogger(), tc.args, noEnv)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
