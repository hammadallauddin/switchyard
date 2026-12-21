package rest_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hammadallauddin/switchyard/internal/infra/rest"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

func newHandler(logs *bytes.Buffer, router *fakeRouter) http.Handler {
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	return rest.NewHandler(logger, rest.Controllers{
		Health: rest.NewHealthController(platform.NewHealth(nil)),
		Chat:   rest.NewChatController(router, testRoute(), logger),
		Docs:   rest.NewDocsController(),
	})
}

func serve(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestNewHandler_Routes(t *testing.T) {
	t.Parallel()
	handler := newHandler(&bytes.Buffer{}, &fakeRouter{})
	tests := map[string]struct {
		method, path string
		want         int
	}{
		"health":       {http.MethodGet, "/health", http.StatusOK},
		"ready":        {http.MethodGet, "/ready", http.StatusOK},
		"chat":         {http.MethodPost, "/v1/chat/completions", http.StatusBadRequest},
		"spec":         {http.MethodGet, "/openapi.yaml", http.StatusOK},
		"swagger ui":   {http.MethodGet, "/docs", http.StatusOK},
		"unknown path": {http.MethodGet, "/nope", http.StatusNotFound},
		"wrong method": {http.MethodPost, "/health", http.StatusMethodNotAllowed},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, serve(t, handler, tc.method, tc.path, "").Code)
		})
	}
}

func TestNewHandler_LogsRequestsButNotHealthChecks(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	handler := newHandler(&logs, &fakeRouter{})

	serve(t, handler, http.MethodGet, "/health", "")
	serve(t, handler, http.MethodGet, "/ready", "")
	assert.Empty(t, logs.String(), "probes are not logged")

	serve(t, handler, http.MethodGet, "/nope", "")
	assert.Contains(t, logs.String(), "/nope")
	assert.Contains(t, logs.String(), "request_id")
}

func TestNewHandler_RequestID(t *testing.T) {
	t.Parallel()
	handler := newHandler(&bytes.Buffer{}, &fakeRouter{})
	tests := map[string]struct {
		sent     string
		keepSent bool
	}{
		"kept when sane":     {sent: "abc-123_x.y", keepSent: true},
		"made when missing":  {sent: ""},
		"made when insane":   {sent: "bad id\twith spaces"},
		"made when too long": {sent: strings.Repeat("a", 129)},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health", http.NoBody)
			request.Header.Set("X-Request-ID", tc.sent)
			handler.ServeHTTP(recorder, request)
			got := recorder.Header().Get("X-Request-ID")
			assert.NotEmpty(t, got)
			assert.Equal(t, tc.keepSent, got == tc.sent)
		})
	}
}

func TestDocs_ServesTheSpecAndSwaggerUI(t *testing.T) {
	t.Parallel()
	handler := newHandler(&bytes.Buffer{}, &fakeRouter{})

	spec := serve(t, handler, http.MethodGet, "/openapi.yaml", "")
	assert.Equal(t, "application/yaml", spec.Header().Get("Content-Type"))
	assert.Contains(t, spec.Body.String(), `swagger: "2.0"`)

	page := serve(t, handler, http.MethodGet, "/docs", "")
	assert.Contains(t, page.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, page.Body.String(), `url: "/openapi.yaml"`)
}
