package rest_test

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/hammadallauddin/switchyard/internal/app/completion"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/infra/rest"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

// observed records what the handler tells its observers.
type observed struct {
	mu        sync.Mutex
	started   int
	finished  []string // "METHOD route status"
	overheads []time.Duration
}

func (o *observed) RequestStarted(context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.started++
}

func (o *observed) RequestFinished(_ context.Context, route, method string, status int, _ time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.finished = append(o.finished, method+" "+route+" "+http.StatusText(status))
}

func (o *observed) Overhead(_ context.Context, overhead time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.overheads = append(o.overheads, overhead)
}

func (o *observed) RateLimited(context.Context, string) {}
func (o *observed) RateLimiterFailed(context.Context)   {}

func (o *observed) snapshot() (int, []string, []time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.started, append([]string(nil), o.finished...), append([]time.Duration(nil), o.overheads...)
}

func newObservedHandler(router *fakeRouter, observer *observed) http.Handler {
	logger := slog.New(slog.DiscardHandler)
	return rest.NewHandler(logger, rest.Controllers{
		Health: rest.NewHealthController(platform.NewHealth(nil)),
		Chat: rest.NewChatController(
			completion.New(router, testRoute(), completion.Deps{Now: time.Now, NewID: rand.Text}), observer, logger),
		Docs:     rest.NewDocsController(),
		Requests: observer,
	})
}

func TestObserve_ReportsEachRequestByRoutePattern(t *testing.T) {
	t.Parallel()
	observer := &observed{}
	handler := newObservedHandler(&fakeRouter{}, observer)
	serve(t, handler, http.MethodGet, "/health", "")
	serve(t, handler, http.MethodGet, "/teams/123", "")

	started, finished, _ := observer.snapshot()
	assert.Equal(t, 2, started)
	assert.Equal(t, []string{"GET /health OK", "GET unmatched Not Found"}, finished,
		"labelled by pattern, never by raw path, so IDs cannot explode the series")
}

func TestChatController_ReportsTheOverheadOfServedCalls(t *testing.T) {
	t.Parallel()
	observer := &observed{}
	whole := newObservedHandler(&fakeRouter{chat: answers}, observer)
	require.Equal(t, http.StatusOK, serve(t, whole, http.MethodPost, "/v1/chat/completions", hello).Code)

	streamed := newObservedHandler(&fakeRouter{stream: chunks(
		chat.Chunk{Delta: "hel"}, chat.Chunk{Delta: "lo"}, chat.Chunk{FinishReason: chat.FinishStop},
	)}, observer)
	require.Equal(t, http.StatusOK, serve(t, streamed, http.MethodPost, "/v1/chat/completions", helloSt).Code)

	failed := newObservedHandler(&fakeRouter{chat: func(context.Context) (routing.Result, error) {
		return routing.Result{}, errors.New("down")
	}}, observer)
	serve(t, failed, http.MethodPost, "/v1/chat/completions", hello)

	_, _, overheads := observer.snapshot()
	require.Len(t, overheads, 2, "one per served call, the stream's at its first chunk; none for the failure")
	for _, overhead := range overheads {
		assert.GreaterOrEqual(t, overhead, time.Duration(0))
	}
}

func TestObserve_TracesEachRequest(t *testing.T) {
	t.Parallel()
	recorder := tracetest.NewSpanRecorder()
	logger := slog.New(slog.DiscardHandler)
	failing := &fakeRouter{chat: func(context.Context) (routing.Result, error) {
		return routing.Result{}, errors.New("down")
	}}
	handler := rest.NewHandler(logger, rest.Controllers{
		Health: rest.NewHealthController(platform.NewHealth(nil)),
		Chat: rest.NewChatController(
			completion.New(failing, testRoute(), completion.Deps{Now: time.Now, NewID: rand.Text}), nil, logger),
		Docs: rest.NewDocsController(),
		Tracing: rest.Tracing{
			Tracer:     sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test"),
			Propagator: propagation.TraceContext{},
		},
	})
	const callerTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	probe := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/health", nil)
	probe.Header.Set("Traceparent", "00-"+callerTrace+"-00f067aa0ba902b7-01")
	handler.ServeHTTP(httptest.NewRecorder(), probe)
	serve(t, handler, http.MethodGet, "/teams/123", "")
	serve(t, handler, http.MethodPost, "/v1/chat/completions", hello)

	spans := recorder.Ended()
	require.Len(t, spans, 3)
	health, unknown, chatCall := spans[0], spans[1], spans[2]
	assert.Equal(t, "GET /health", health.Name())
	assert.Equal(t, trace.SpanKindServer, health.SpanKind())
	assert.Equal(t, callerTrace, health.SpanContext().TraceID().String(), "joins the caller's trace")
	assert.Contains(t, health.Attributes(), attribute.String("http.route", "/health"))
	assert.Contains(t, health.Attributes(), attribute.Int("http.response.status_code", http.StatusOK))
	assert.Equal(t, "GET", unknown.Name(), "no route, so no path in the name")
	assert.Equal(t, codes.Unset, unknown.Status().Code, "a 404 is the caller's mistake")
	assert.Equal(t, "POST /v1/chat/completions", chatCall.Name())
	assert.Equal(t, codes.Error, chatCall.Status().Code, "a 5xx is the gateway's")
}
