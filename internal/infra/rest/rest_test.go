package rest_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hammadallauddin/switchyard/internal/infra/rest"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

func serve(t *testing.T, handler http.Handler, method, path string) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody))
	return recorder.Code
}

func TestNewHandler_Routes(t *testing.T) {
	t.Parallel()
	handler := rest.NewHandler(slog.New(slog.DiscardHandler), platform.NewHealth(nil))
	tests := map[string]struct {
		method, path string
		want         int
	}{
		"health":       {http.MethodGet, "/healthz", http.StatusOK},
		"ready":        {http.MethodGet, "/readyz", http.StatusOK},
		"unknown path": {http.MethodGet, "/nope", http.StatusNotFound},
		"wrong method": {http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, serve(t, handler, tc.method, tc.path))
		})
	}
}

func TestNewHandler_LogsRequestsButNotHealthChecks(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := rest.NewHandler(slog.New(slog.NewJSONHandler(&logs, nil)), platform.NewHealth(nil))

	serve(t, handler, http.MethodGet, "/healthz")
	serve(t, handler, http.MethodGet, "/readyz")
	assert.Empty(t, logs.String(), "probes are not logged")

	serve(t, handler, http.MethodGet, "/nope")
	assert.Contains(t, logs.String(), "/nope")
}
