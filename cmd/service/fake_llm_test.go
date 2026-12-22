//go:build e2e

package main_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/mock/llm"
)

// startFakeLLM serves the mock LLM provider (internal/mock/llm) on addr.
// The caller closes it.
func startFakeLLM(addr string) (*httptest.Server, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	server := httptest.NewUnstartedServer(llm.NewServer(llm.Config{}).Handler())
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	return server, nil
}

// startMock serves a fake LLM provider of the test's own, on a free port,
// until the test ends, and returns its base URL. Use it to inject faults
// without touching the provider TestMain started.
func startMock(t *testing.T) string {
	t.Helper()
	server, err := startFakeLLM("127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(server.Close)
	return server.URL
}

// addFault tells the fake provider at mockURL to fail.
func addFault(t *testing.T, mockURL, fault string) {
	t.Helper()
	response := do(t, http.MethodPost, mockURL+"/_mock/faults", fault)
	require.Less(t, response.code, 300, response.body)
}
