package routing_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
)

const (
	primary   = "gemini-primary"
	secondary = "gemini-secondary"
	waitFor   = 2 * time.Second
	tick      = 5 * time.Millisecond
)

// fake is a provider whose answers the test scripts per call (0, 1, ...).
type fake struct {
	name   string
	chat   func(ctx context.Context, call int) (chat.Response, error)
	stream func(ctx context.Context, call int) (<-chan chat.Chunk, error)

	mu       sync.Mutex
	requests []chat.Request
}

func (f *fake) Name() string { return f.name }

func (f *fake) Chat(ctx context.Context, request chat.Request) (chat.Response, error) {
	return f.chat(ctx, f.record(request))
}

func (f *fake) Stream(ctx context.Context, request chat.Request) (<-chan chat.Chunk, error) {
	return f.stream(ctx, f.record(request))
}

func (f *fake) record(request chat.Request) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, request)
	return len(f.requests) - 1
}

func (f *fake) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func answers(context.Context, int) (chat.Response, error) {
	return chat.Response{Content: "hello", FinishReason: chat.FinishStop}, nil
}

func fails(err *provider.Error) func(context.Context, int) (chat.Response, error) {
	return func(context.Context, int) (chat.Response, error) { return chat.Response{}, err }
}

func hangs(ctx context.Context, _ int) (chat.Response, error) {
	<-ctx.Done()
	return chat.Response{}, provider.Classify("hanging", ctx.Err())
}

func status(name string, code int) *provider.Error {
	return &provider.Error{
		Provider: name, Status: code, Retryable: provider.RetryableStatus(code), Err: errors.New("upstream"),
	}
}

func route(entries ...string) policy.Route {
	r := policy.Route{Alias: "support-default", AttemptTimeout: time.Minute}
	for _, name := range entries {
		r.Entries = append(r.Entries, policy.Entry{Provider: name, Model: name + "-model", MaxOutputTokens: 1024})
	}
	return r
}

// newRouter builds a router whose sleeps are recorded, not waited.
func newRouter(t *testing.T, opts routing.Options, providers ...*fake) (*routing.Router, *[]time.Duration) {
	t.Helper()
	var mu sync.Mutex
	waits := &[]time.Duration{}
	opts.Sleep = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		*waits = append(*waits, d)
		return nil
	}
	opts.Random = func() float64 { return 0.5 }
	byName := make(map[string]provider.Provider, len(providers))
	for _, p := range providers {
		byName[p.name] = p
	}
	return routing.New(byName, opts), waits
}

func request() chat.Request {
	return chat.Request{Messages: []chat.Message{{Role: chat.RoleUser, Content: "hi"}}}
}

func TestRouter_FallsBackOnRetryableError(t *testing.T) {
	t.Parallel()
	first := &fake{name: primary, chat: fails(status(primary, http.StatusServiceUnavailable))}
	second := &fake{name: secondary, chat: answers}
	router, waits := newRouter(t, routing.DefaultOptions(), first, second)

	result, err := router.Chat(t.Context(), route(primary, secondary), request())
	require.NoError(t, err)
	assert.Equal(t, "hello", result.Response.Content)
	assert.Equal(t, secondary, result.Provider)
	assert.Equal(t, secondary+"-model", result.Model)
	assert.Equal(t, 2, first.calls(), "one retry on the same entry before falling back")
	require.Len(t, result.Attempts, 3)
	assert.Equal(t, http.StatusServiceUnavailable, result.Attempts[0].Status)
	require.NoError(t, result.Attempts[2].Err)
	assert.Equal(t, []time.Duration{100 * time.Millisecond}, *waits, "half of the 200ms first backoff")
}

// steppingClock moves a millisecond forward each time it is read.
func steppingClock() func() time.Time {
	var mu sync.Mutex
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	}
}

func TestRouter_ReportsTheTimeSpentUpstream(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.Now = steppingClock()
	router, _ := newRouter(t, opts, &fake{name: primary, chat: answers})
	result, err := router.Chat(t.Context(), route(primary), request())
	require.NoError(t, err)
	assert.Positive(t, result.Upstream, "the clock was read before and after the attempts")
}

func TestRouter_DoesNotFallBackOn400(t *testing.T) {
	t.Parallel()
	first := &fake{name: primary, chat: fails(status(primary, http.StatusBadRequest))}
	second := &fake{name: secondary, chat: answers}
	router, _ := newRouter(t, routing.DefaultOptions(), first, second)

	result, err := router.Chat(t.Context(), route(primary, secondary), request())
	providerErr, ok := errors.AsType[*provider.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, http.StatusBadRequest, providerErr.Status)
	assert.Zero(t, second.calls())
	assert.Len(t, result.Attempts, 1)
}

func TestRouter_400DoesNotTripBreaker(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.BreakerFailures = 1
	first := &fake{name: primary, chat: fails(status(primary, http.StatusBadRequest))}
	router, _ := newRouter(t, opts, first)
	for range 3 {
		_, err := router.Chat(t.Context(), route(primary), request())
		require.Error(t, err)
	}
	assert.Equal(t, routing.Closed, router.BreakerStates()[primary])
}

func TestRouter_SkipsOpenBreaker(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.Retries, opts.BreakerFailures = 0, 1
	first := &fake{name: primary, chat: fails(status(primary, http.StatusTooManyRequests))}
	second := &fake{name: secondary, chat: answers}
	router, _ := newRouter(t, opts, first, second)

	_, err := router.Chat(t.Context(), route(primary, secondary), request())
	require.NoError(t, err)
	assert.Equal(t, routing.Open, router.BreakerStates()[primary])

	result, err := router.Chat(t.Context(), route(primary, secondary), request())
	require.NoError(t, err)
	assert.Equal(t, 1, first.calls(), "the open breaker kept the second request away")
	require.ErrorIs(t, result.Attempts[0].Err, routing.ErrCircuitOpen)
	assert.Equal(t, secondary, result.Provider)
}

func TestRouter_UnknownProviderInstance(t *testing.T) {
	t.Parallel()
	second := &fake{name: secondary, chat: answers}
	router, _ := newRouter(t, routing.DefaultOptions(), second)

	result, err := router.Chat(t.Context(), route("ghost", secondary), request())
	require.NoError(t, err)
	require.ErrorIs(t, result.Attempts[0].Err, routing.ErrProviderNotConfigured)
	assert.Equal(t, "ghost", result.Attempts[0].Provider)
}

func TestRouter_AllFail_ExhaustedError(t *testing.T) {
	t.Parallel()
	first := &fake{name: primary, chat: fails(status(primary, http.StatusServiceUnavailable))}
	second := &fake{name: secondary, chat: fails(status(secondary, http.StatusBadGateway))}
	router, _ := newRouter(t, routing.DefaultOptions(), first, second)

	_, err := router.Chat(t.Context(), route(primary, secondary), request())
	exhausted, ok := errors.AsType[*routing.ExhaustedError](err)
	require.True(t, ok, "got %v", err)
	assert.Len(t, exhausted.Attempts, 4)
	assert.Contains(t, err.Error(), "all 4 attempts failed")
	providerErr, ok := errors.AsType[*provider.Error](err)
	require.True(t, ok, "unwraps to the last failure")
	assert.Equal(t, http.StatusBadGateway, providerErr.Status)
}

func TestRouter_AttemptTimeout(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.Retries = 0
	first := &fake{name: primary, chat: hangs}
	second := &fake{name: secondary, chat: answers}
	router, _ := newRouter(t, opts, first, second)
	r := route(primary, secondary)
	r.AttemptTimeout = 20 * time.Millisecond

	result, err := router.Chat(t.Context(), r, request())
	require.NoError(t, err)
	require.ErrorIs(t, result.Attempts[0].Err, context.DeadlineExceeded)
	assert.Equal(t, secondary, result.Provider)
}

func TestRouter_RequestTimeoutBoundsChain(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.RequestTimeout = 20 * time.Millisecond
	first := &fake{name: primary, chat: hangs}
	second := &fake{name: secondary, chat: answers}
	router, _ := newRouter(t, opts, first, second)

	_, err := router.Chat(t.Context(), route(primary, secondary), request())
	_, ok := errors.AsType[*routing.ExhaustedError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, 1, first.calls(), "no retry once the chain's time is up")
	assert.Zero(t, second.calls())
}

func TestRouter_ParentCancelStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	first := &fake{name: primary, chat: func(ctx context.Context, _ int) (chat.Response, error) {
		cancel()
		<-ctx.Done()
		return chat.Response{}, provider.Classify(primary, ctx.Err())
	}}
	second := &fake{name: secondary, chat: answers}
	router, _ := newRouter(t, routing.DefaultOptions(), first, second)

	_, err := router.Chat(ctx, route(primary, secondary), request())
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, second.calls())
	assert.Equal(t, routing.Closed, router.BreakerStates()[primary], "a leaving client is not the provider's fault")
}

func TestRouter_SkipsRetryWhenRetryAfterTooLong(t *testing.T) {
	t.Parallel()
	quota := status(primary, http.StatusTooManyRequests)
	quota.RetryAfter = time.Minute
	first := &fake{name: primary, chat: fails(quota)}
	second := &fake{name: secondary, chat: answers}
	router, waits := newRouter(t, routing.DefaultOptions(), first, second)

	result, err := router.Chat(t.Context(), route(primary, secondary), request())
	require.NoError(t, err)
	assert.Equal(t, 1, first.calls())
	assert.Empty(t, *waits)
	assert.Equal(t, secondary, result.Provider)
}

func TestRouter_WaitsAtLeastRetryAfter(t *testing.T) {
	t.Parallel()
	busy := status(primary, http.StatusTooManyRequests)
	busy.RetryAfter = time.Second
	first := &fake{name: primary, chat: func(_ context.Context, call int) (chat.Response, error) {
		if call == 0 {
			return chat.Response{}, busy
		}
		return chat.Response{Content: "later"}, nil
	}}
	router, waits := newRouter(t, routing.DefaultOptions(), first)

	result, err := router.Chat(t.Context(), route(primary), request())
	require.NoError(t, err)
	assert.Equal(t, "later", result.Response.Content)
	assert.Equal(t, []time.Duration{time.Second}, *waits)
}

func TestRouter_AppliesTheEntry(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ asked, want int }{
		"no limit asked":    {asked: 0, want: 1024},
		"above the entry's": {asked: 4096, want: 1024},
		"below is kept":     {asked: 100, want: 100},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := &fake{name: primary, chat: answers}
			router, _ := newRouter(t, routing.DefaultOptions(), first)
			r := route(primary)
			r.Entries[0].Reasoning = chat.ReasoningHigh
			req := request()
			req.Model, req.MaxTokens = "alias-from-client", tc.asked

			_, err := router.Chat(t.Context(), r, req)
			require.NoError(t, err)
			sent := first.requests[0]
			assert.Equal(t, primary+"-model", sent.Model)
			assert.Equal(t, tc.want, sent.MaxTokens)
			assert.Equal(t, chat.ReasoningHigh, sent.Reasoning)
		})
	}
}

func TestExhaustedError_NoAttempts(t *testing.T) {
	t.Parallel()
	err := &routing.ExhaustedError{}
	assert.Equal(t, "route has no entries", err.Error())
	assert.NoError(t, err.Unwrap())
}

func TestRouter_RealSleepWaitsThenRetries(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.BackoffBase = time.Millisecond
	first := &fake{name: primary, chat: func(_ context.Context, call int) (chat.Response, error) {
		if call == 0 {
			return chat.Response{}, status(primary, http.StatusServiceUnavailable)
		}
		return chat.Response{Content: "retried"}, nil
	}}
	router := routing.New(map[string]provider.Provider{primary: first}, opts)

	result, err := router.Chat(t.Context(), route(primary), request())
	require.NoError(t, err)
	assert.Equal(t, "retried", result.Response.Content)
}

func TestRouter_BackoffCutShortByRequestTimeout(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.BackoffBase, opts.BackoffMax, opts.RequestTimeout = time.Hour, time.Hour, 20*time.Millisecond
	first := &fake{name: primary, chat: fails(status(primary, http.StatusServiceUnavailable))}
	second := &fake{name: secondary, chat: answers}
	router := routing.New(map[string]provider.Provider{primary: first, secondary: second}, opts)

	_, err := router.Chat(t.Context(), route(primary, secondary), request())
	_, ok := errors.AsType[*routing.ExhaustedError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, 1, first.calls())
	assert.Zero(t, second.calls(), "the chain's time ran out during the backoff")
}
