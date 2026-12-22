//go:build e2e

package main_test

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	// chatRequest is the smallest chat completion request.
	chatRequest = `{"model":"anything","messages":[{"role":"user","content":"hi"}]}`
	// streamRequest asks for the same answer as server-sent events.
	streamRequest = `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`
)

// reply is an HTTP response, read in full.
type reply struct {
	code   int
	header http.Header
	body   string
}

// do sends a request and reads the whole response. A connection error
// returns the zero reply, so eventual checks can poll with it.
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

// gatewayConfig is a complete config: a model chain over the given
// providers (name, mock URL), in order. The server block is last, so tests
// can add keys to it.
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
