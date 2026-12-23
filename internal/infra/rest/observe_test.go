package rest_test

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
