//go:build e2e

// Package main_test runs the service's Run end to end: config loading, the
// gateway over real provider adapters talking to the in-process mock
// provider, health checks, readiness during shutdown and a clean stop.
package main_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	main "github.com/hammadallauddin/switchyard/cmd/service"
	"github.com/hammadallauddin/switchyard/internal/mock/llm"
)

const (
	waitFor = 5 * time.Second
	tick    = 20 * time.Millisecond
	// testProfileMockAddr is where configuration-test.yaml expects the mock.
	testProfileMockAddr = "127.0.0.1:18090"
	chatRequest         = `{"model":"anything","messages":[{"role":"user","content":"hi"}]}`
	streamRequest       = `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`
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

// startMock serves the mock provider on addr ("" for any free port) and
// returns its base URL.
func startMock(t *testing.T, addr string) string {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	listener, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(llm.NewServer(llm.Config{}).Handler())
	require.NoError(t, server.Listener.Close())
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

// addFault tells the mock at mockURL to fail.
func addFault(t *testing.T, mockURL, fault string) {
	t.Helper()
	response := do(t, http.MethodPost, mockURL+"/_mock/faults", fault)
	require.Less(t, response.code, 300, response.body)
}

type reply struct {
	code   int
	header http.Header
	body   string
}

func do(t *testing.T, method, url, body string) reply {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return reply{}
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return reply{code: response.StatusCode, header: response.Header, body: string(data)}
}

// startService runs the service with the config at path until the test
// ends, when it requires a clean shutdown. It returns the base URL.
func startService(t *testing.T, port, path string, getenv func(string) string, logs io.Writer) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, logs, []string{"-config", path}, getenv) }()
	baseURL := "http://127.0.0.1:" + port
	require.Eventually(t, func() bool { return do(t, http.MethodGet, baseURL+"/healthz", "").code == http.StatusOK },
		waitFor, tick)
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

// gatewayConfig is a complete config: a model chain over the given
// providers (name, mock URL), in order. The server block is last, so tests can add
// keys to it.
func gatewayConfig(port string, providers ...[2]string) string {
	var config strings.Builder
	config.WriteString("service:\n  name: switchyard-e2e\nrouting:\n  backoff_base: 1ms\n  backoff_max: 1ms\nproviders:\n")
	for _, p := range providers {
		config.WriteString("  - {name: " + p[0] + ", type: gemini, base_url: " + p[1] +
			", api_key_env: " + strings.ToUpper(strings.ReplaceAll(p[0], "-", "_")) + "_KEY}\n")
	}
	config.WriteString("model:\n  attempt_timeout: 5s\n  chain:\n")
	for _, p := range providers {
		config.WriteString("    - {provider: " + p[0] + ", model: gemini-3.6-flash}\n")
	}
	config.WriteString("server:\n  port: " + port + "\n  drain_timeout: 1s\n")
	return config.String()
}

// events splits an SSE body into its data payloads.
func events(body string) []string {
	var data []string
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		if payload, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			data = append(data, payload)
		}
	}
	return data
}

// TestE2E_RunsWithTheTestProfile boots the service with the shipped test
// config and the mock on that config's fixed ports, and uses the gateway.
func TestE2E_RunsWithTheTestProfile(t *testing.T) {
	t.Parallel()
	startMock(t, testProfileMockAddr)
	baseURL := startService(t, "18080", shipped("test"), fakeKeys, io.Discard)

	assert.Equal(t, http.StatusOK, do(t, http.MethodGet, baseURL+"/readyz", "").code)

	answer := do(t, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, answer.code, answer.body)
	assert.Equal(t, "gemini-primary", answer.header.Get("X-Switchyard-Provider"))
	assert.NotEmpty(t, answer.header.Get("X-Request-ID"))
	assert.Contains(t, answer.body, llm.DefaultReply)
	assert.Contains(t, answer.body, `"model":"gemini-3.6-flash"`, "the model that answered")

	stream := do(t, http.MethodPost, baseURL+"/v1/chat/completions", streamRequest)
	require.Equal(t, http.StatusOK, stream.code, stream.body)
	data := events(stream.body)
	require.GreaterOrEqual(t, len(data), 3)
	assert.Equal(t, "[DONE]", data[len(data)-1])
	assert.Contains(t, data[len(data)-2], `"finish_reason":"stop"`)
	var text strings.Builder
	for _, payload := range data[:len(data)-1] {
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		require.NoError(t, json.Unmarshal([]byte(payload), &chunk))
		text.WriteString(chunk.Choices[0].Delta.Content)
	}
	assert.Equal(t, llm.DefaultReply, text.String())
}

func TestE2E_ShippedConfigsAreValid(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"local", "staging"} {
		t.Run(profile, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(shipped(profile))
			require.NoError(t, err)
			port := freePort(t)
			portLine := regexp.MustCompile(`(?m)^(\s*port:).*$`)
			config := portLine.ReplaceAllString(string(content), "${1} "+port) // only the port changes
			startService(t, port, writeConfig(t, config), fakeKeys, io.Discard)
		})
	}
}

func TestE2E_GeminiQuotaFallsBackToSecondKey(t *testing.T) {
	t.Parallel()
	primary, secondary := startMock(t, ""), startMock(t, "")
	addFault(t, primary, `{"status":429}`) // key A's quota is gone, for good
	port := freePort(t)
	baseURL := startService(t, port,
		writeConfig(t, gatewayConfig(port, [2]string{"gemini-primary", primary}, [2]string{"gemini-secondary", secondary})),
		fakeKeys, io.Discard)

	answer := do(t, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, answer.code, answer.body)
	assert.Equal(t, "gemini-secondary", answer.header.Get("X-Switchyard-Provider"))
	assert.Contains(t, do(t, http.MethodGet, primary+"/_mock/requests", "").body, `"gemini-3.6-flash":1`,
		"key A was tried once: its quota error asks for a longer wait than backoff_max, so no retry")
}

func TestE2E_AllProvidersDown502ListsAttempts(t *testing.T) {
	t.Parallel()
	primary, secondary := startMock(t, ""), startMock(t, "")
	addFault(t, primary, `{"status":503}`)
	addFault(t, secondary, `{"status":500}`)
	port := freePort(t)
	baseURL := startService(t, port,
		writeConfig(t, gatewayConfig(port, [2]string{"gemini-primary", primary}, [2]string{"gemini-secondary", secondary})),
		fakeKeys, io.Discard)

	answer := do(t, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest)
	assert.Equal(t, http.StatusBadGateway, answer.code)
	var body struct {
		Error struct {
			Code     string           `json:"code"`
			Attempts []map[string]any `json:"attempts"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer.body), &body))
	assert.Equal(t, "upstream_unavailable", body.Error.Code)
	assert.Len(t, body.Error.Attempts, 4, "two tries on each key")
}

func TestE2E_LogsWithTheConfiguredName(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	var logs bytes.Buffer
	config := gatewayConfig(port, [2]string{"gemini-primary", "http://127.0.0.1:1"})
	args := []string{"-config", writeConfig(t, config)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, &logs, args, fakeKeys) }()
	healthy := func() bool {
		return do(t, http.MethodGet, "http://127.0.0.1:"+port+"/healthz", "").code == http.StatusOK
	}
	require.Eventually(t, healthy, waitFor, tick)
	cancel()
	require.NoError(t, <-done)

	first, _, _ := bytes.Cut(logs.Bytes(), []byte("\n")) // read only after Run returned
	var line map[string]any
	require.NoError(t, json.Unmarshal(first, &line))
	assert.Equal(t, "switchyard-e2e", line["service"])
	assert.Equal(t, "listening", line["msg"])
	assert.Equal(t, []any{"gemini-primary/gemini-3.6-flash"}, line["model_chain"])
	assert.NotContains(t, logs.String(), "fake-key", "keys are never logged")
}

func TestE2E_RejectsBadConfig(t *testing.T) {
	t.Parallel()
	valid := gatewayConfig("8080", [2]string{"gemini-primary", "http://127.0.0.1:1"})
	configFile := func(content string) []string { return []string{"-config", writeConfig(t, content)} }
	tests := map[string]struct {
		args    []string
		getenv  func(string) string
		wantErr string
	}{
		"missing file":    {args: []string{"-config", filepath.Join(t.TempDir(), "absent.yaml")}, wantErr: "read config"},
		"unknown key":     {args: configFile(valid + "  listen: :80\n"), wantErr: "listen"},
		"bad drain":       {args: configFile("server:\n  drain_timeout: -1s\n"), wantErr: "server.drain_timeout"},
		"bad header wait": {args: configFile("server:\n  read_header_timeout: -1s\n"), wantErr: "server.read_header_timeout"},
		"no port":         {args: configFile("server:\n  drain_timeout: 1s\n"), wantErr: "server.port"},
		"port too high":   {args: configFile("server:\n  port: 70000\n"), wantErr: "server.port"},
		"no name":         {args: configFile("server:\n  port: 8080\n"), wantErr: "service.name"},
		"no model chain":  {args: configFile("service:\n  name: x\nserver:\n  port: 8080\n"), wantErr: "model: "},
		"bad level":       {args: configFile(valid + "log:\n  level: loud\n"), wantErr: "log.level"},
		"negative retries": {
			args: configFile(strings.Replace(valid, "routing:\n", "routing:\n  retries: -1\n", 1)), wantErr: "routing.retries",
		},
		"unknown provider in route": {
			args:    configFile(strings.Replace(valid, "provider: gemini-primary", "provider: ghost", 1)),
			wantErr: "model.chain[0]: provider ghost is not in providers",
		},
		"duplicate provider": {
			args:    configFile(strings.Replace(valid, "model:", "  - {name: gemini-primary, type: gemini}\nmodel:", 1)),
			wantErr: "gemini-primary is defined twice",
		},
		"invalid chain": {
			args:    configFile(strings.Replace(valid, "attempt_timeout: 5s", "attempt_timeout: 0s", 1)),
			wantErr: "attempt_timeout",
		},
		"unknown provider type": {
			args: configFile(strings.Replace(valid, "type: gemini", "type: palm", 1)), wantErr: "unknown provider type",
		},
		"missing key":     {args: configFile(valid), getenv: noEnv, wantErr: "GEMINI_PRIMARY_KEY"},
		"unknown flag":    {args: []string{"-port", "80"}, wantErr: "parse flags"},
		"stray argument":  {args: append(configFile(valid), "extra"), wantErr: "unexpected arguments"},
		"profile default": {args: nil, wantErr: "resources/config/configuration-local.yaml"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			getenv := tc.getenv
			if getenv == nil {
				getenv = fakeKeys
			}
			err := main.Run(t.Context(), io.Discard, tc.args, getenv)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
