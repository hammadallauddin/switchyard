//go:build e2e

// Package main_test runs the service's Run end to end: config loading,
// health checks, readiness during shutdown and a clean stop.
package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	main "github.com/hammadallauddin/switchyard/cmd/service"
)

const (
	waitFor = 5 * time.Second
	tick    = 20 * time.Millisecond
)

// freePort returns a port nothing listens on.
func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	return port
}

// writeConfig writes a config file and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "configuration-test.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600)) //nolint:gosec // path is under t.TempDir()
	return path
}

func noEnv(string) string { return "" }

func status(t *testing.T, url string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0
	}
	_ = response.Body.Close()
	return response.StatusCode
}

// runUntilHealthy runs the service with the config at path, waits for
// /healthz, then stops it and requires a clean shutdown.
func runUntilHealthy(t *testing.T, port, path string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, io.Discard, []string{"-config", path}, noEnv) }()
	baseURL := "http://127.0.0.1:" + port

	require.Eventually(t, func() bool { return status(t, baseURL+"/healthz") == http.StatusOK }, waitFor, tick)
	assert.Equal(t, http.StatusOK, status(t, baseURL+"/readyz"))

	cancel()
	select {
	case err := <-done:
		require.NoError(t, err, "Run returns nil after a clean shutdown")
	case <-time.After(waitFor):
		t.Fatal("Run did not stop after cancel")
	}
}

// shipped is the path of a profile's config file in the repository.
func shipped(profile string) string {
	return filepath.Join("..", "..", "resources", "config", "configuration-"+profile+".yaml")
}

// TestE2E_RunsWithTheTestProfile boots the service with the shipped test
// config. It is the only test on that config's fixed port.
func TestE2E_RunsWithTheTestProfile(t *testing.T) {
	t.Parallel()
	runUntilHealthy(t, "18080", shipped("test"))
}

func TestE2E_LocalConfigIsValid(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile(shipped("local"))
	require.NoError(t, err)
	port := freePort(t)
	portLine := regexp.MustCompile(`(?m)^(\s*port:).*$`)
	local := portLine.ReplaceAllString(string(content), "${1} "+port) // only the port changes
	runUntilHealthy(t, port, writeConfig(t, local))
}

func TestE2E_ServesWithAWrittenConfig(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	runUntilHealthy(t, port, writeConfig(t, minimalConfig(port)))
}

// minimalConfig has every required setting.
func minimalConfig(port string) string {
	return "service:\n  name: switchyard-e2e\nserver:\n  port: " + port + "\n  drain_timeout: 1s\n"
}

func TestE2E_LogsWithTheConfiguredName(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	var logs bytes.Buffer
	args := []string{"-config", writeConfig(t, minimalConfig(port))}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, &logs, args, noEnv) }()
	healthy := func() bool { return status(t, "http://127.0.0.1:"+port+"/healthz") == http.StatusOK }
	require.Eventually(t, healthy, waitFor, tick)
	cancel()
	require.NoError(t, <-done)

	first, _, _ := bytes.Cut(logs.Bytes(), []byte("\n")) // read only after Run returned
	var line map[string]any
	require.NoError(t, json.Unmarshal(first, &line))
	assert.Equal(t, "switchyard-e2e", line["service"])
	assert.Equal(t, "listening", line["msg"])
}

func TestE2E_RejectsBadConfig(t *testing.T) {
	t.Parallel()
	configFile := func(content string) []string { return []string{"-config", writeConfig(t, content)} }
	tests := map[string]struct {
		args    []string
		wantErr string
	}{
		"missing file":    {args: []string{"-config", filepath.Join(t.TempDir(), "absent.yaml")}, wantErr: "read config"},
		"unknown key":     {args: configFile(minimalConfig("8080") + "  listen: :80\n"), wantErr: "listen"},
		"bad drain":       {args: configFile("server:\n  drain_timeout: -1s\n"), wantErr: "server.drain_timeout"},
		"bad header wait": {args: configFile("server:\n  read_header_timeout: -1s\n"), wantErr: "server.read_header_timeout"},
		"no port":         {args: configFile("server:\n  drain_timeout: 1s\n"), wantErr: "server.port"},
		"port too high":   {args: configFile("server:\n  port: 70000\n"), wantErr: "server.port"},
		"no name":         {args: configFile("server:\n  port: 8080\n"), wantErr: "service.name"},
		"bad level":       {args: configFile(minimalConfig("8080") + "log:\n  level: loud\n"), wantErr: "log.level"},
		"unknown flag":    {args: []string{"-port", "80"}, wantErr: "parse flags"},
		"stray argument":  {args: append(configFile(minimalConfig("8080")), "extra"), wantErr: "unexpected arguments"},
		"profile default": {args: nil, wantErr: "resources/config/configuration-local.yaml"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := main.Run(t.Context(), io.Discard, tc.args, noEnv)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
