//go:build e2e

// Package main_test is the service's end-to-end spec. It runs the real Run,
// wired the way production wires it, against fakes of the outside systems:
// config loading, the gateway over real provider adapters talking to a fake
// LLM provider, health checks and a clean stop.
//
// TestMain mirrors main.go step by step: it starts the resources the
// service needs, builds the config that points at them, starts the service
// and waits until it is healthy, runs the scenarios, then shuts the service
// down gracefully and closes the resources. Scenarios that need a different
// config start their own instance with startService.
//
// Scenarios live in one file per feature: chat_completions_test.go,
// config_test.go. Shared helpers are in fixtures_test.go, and the fake LLM
// provider in fake_llm_test.go.
package main_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	main "github.com/hammadallauddin/switchyard/cmd/service"
)

const (
	// waitFor bounds startup, each eventual check and shutdown.
	waitFor = 5 * time.Second
	// tick is how often an eventual check polls.
	tick = 20 * time.Millisecond
	// testProfilePort must match server.port in configuration-test.yaml.
	testProfilePort = "18080"
	// testProfileLLMAddr must match the providers' base_url in
	// configuration-test.yaml.
	testProfileLLMAddr = "127.0.0.1:18090"
)

var errRunStopped = errors.New("the service stopped before it was healthy")

// serviceURL is the base URL of the service TestMain starts. Scenarios that
// need no special config call it.
var serviceURL string //nolint:gochecknoglobals // set once by TestMain, then only read

func TestMain(m *testing.M) {
	os.Exit(runE2E(m))
}

// runE2E does what main.Run does in production, for the e2e tests, and
// returns the exit code.
func runE2E(m *testing.M) int {
	// 1. Resources: the fake LLM provider the gateway calls. Database, queue
	// and bucket containers start here as later phases add them.
	llm, err := startFakeLLM(testProfileLLMAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e: start the fake LLM provider:", err)
		return 1
	}
	defer llm.Close()

	// 2. Config: the shipped test profile, which points at those resources.
	args := []string{"-config", shipped("test")}

	// 3. Start the service and wait until it is healthy.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, io.Discard, args, fakeKeys) }()
	serviceURL = "http://127.0.0.1:" + testProfilePort
	if err := waitHealthy(serviceURL, done); err != nil {
		fmt.Fprintln(os.Stderr, "e2e: start the service:", err)
		return 1
	}

	// 4. Run the scenarios.
	code := m.Run()

	// 5. Graceful shutdown: Run must return nil soon after its context ends.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			fmt.Fprintln(os.Stderr, "e2e: the service did not stop cleanly:", err)
			code = 1
		}
	case <-time.After(waitFor):
		fmt.Fprintln(os.Stderr, "e2e: the service did not stop within", waitFor)
		code = 1
	}
	return code
}

// waitHealthy polls baseURL/health until it answers 200, Run returns
// (on done), or waitFor passes.
func waitHealthy(baseURL string, done <-chan error) error {
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			return fmt.Errorf("%w: %w", errRunStopped, err)
		default:
		}
		if healthy(baseURL) {
			return nil
		}
		time.Sleep(tick)
	}
	return fmt.Errorf("no healthy answer from %s within %s", baseURL, waitFor)
}

// healthy reports whether baseURL/health answers 200.
func healthy(baseURL string) bool {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+"/health", nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// startService runs another instance of the service, with the config at
// path, until the test ends, when it requires a clean shutdown. It returns
// the base URL.
func startService(t *testing.T, port, path string, getenv func(string) string, logs io.Writer) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, logs, []string{"-config", path}, getenv) }()
	baseURL := "http://127.0.0.1:" + port
	require.NoError(t, waitHealthy(baseURL, done))
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err, "Run returns nil after a clean shutdown")
		case <-time.After(waitFor):
			t.Error("Run did not stop after cancel")
		}
	})
	return baseURL
}

// shipped is the path of a profile's config file in the repository.
func shipped(profile string) string {
	return filepath.Join("..", "..", "resources", "config", "configuration-"+profile+".yaml")
}

// writeConfig writes a config file and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "configuration-test.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600)) //nolint:gosec // path is under t.TempDir()
	return path
}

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

// fakeKeys supplies a made-up value for every API key variable.
func fakeKeys(name string) string {
	for _, suffix := range []string{"_KEY", "_KEY_PRIMARY", "_KEY_SECONDARY"} {
		if strings.HasSuffix(name, suffix) {
			return "fake-key-for-" + name
		}
	}
	return ""
}

func noEnv(string) string { return "" }
