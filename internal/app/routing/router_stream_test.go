package routing_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// streams returns a provider stream that sends chunks, then holds the
// channel open until ctx is done (hold) or closes it.
func streams(hold bool, chunks ...chat.Chunk) func(context.Context, int) (<-chan chat.Chunk, error) {
	return func(ctx context.Context, _ int) (<-chan chat.Chunk, error) {
		out := make(chan chat.Chunk)
		go func() {
			defer close(out)
			for _, chunk := range chunks {
				select {
				case out <- chunk:
				case <-ctx.Done():
					return
				}
			}
			if hold {
				<-ctx.Done()
			}
		}()
		return out, nil
	}
}

func delta(text string) chat.Chunk { return chat.Chunk{Delta: text} }

func finish() chat.Chunk { return chat.Chunk{FinishReason: chat.FinishStop} }

// collect reads the stream until it closes.
func collect(t *testing.T, chunks <-chan chat.Chunk) []chat.Chunk {
	t.Helper()
	var got []chat.Chunk
	timeout := time.After(waitFor)
	for {
		select {
		case chunk, ok := <-chunks:
			if !ok {
				return got
			}
			got = append(got, chunk)
		case <-timeout:
			t.Fatal("stream did not close")
		}
	}
}

func TestRouter_StreamFallsBackBeforeFirstChunk(t *testing.T) {
	t.Parallel()
	first := &fake{name: primary, stream: streams(false, chat.Chunk{Err: status(primary, http.StatusServiceUnavailable)})}
	second := &fake{name: secondary, stream: streams(false, delta("hel"), delta("lo"), finish())}
	router, _ := newRouter(t, routing.DefaultOptions(), first, second)

	stream, err := router.Stream(t.Context(), route(primary, secondary), request())
	require.NoError(t, err)
	assert.Equal(t, secondary, stream.Provider)
	assert.Len(t, stream.Attempts, 3)
	assert.Equal(t, []chat.Chunk{delta("hel"), delta("lo"), finish()}, collect(t, stream.Chunks))
}

func TestRouter_StreamFallsBackWhenStartFails(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.Retries = 0
	first := &fake{name: primary, stream: func(context.Context, int) (<-chan chat.Chunk, error) {
		return nil, status(primary, http.StatusInternalServerError)
	}}
	empty := &fake{name: "empty", stream: streams(false)}
	second := &fake{name: secondary, stream: streams(false, delta("hi"), finish())}
	router, _ := newRouter(t, opts, first, empty, second)

	stream, err := router.Stream(t.Context(), route(primary, "empty", secondary), request())
	require.NoError(t, err)
	assert.Equal(t, secondary, stream.Provider)
	assert.Equal(t, http.StatusInternalServerError, stream.Attempts[0].Status)
	require.ErrorContains(t, stream.Attempts[1].Err, "before its first chunk")
	collect(t, stream.Chunks)
}

func TestRouter_StreamNoFallbackAfterFirstChunk(t *testing.T) {
	t.Parallel()
	cut := status(primary, http.StatusServiceUnavailable)
	first := &fake{name: primary, stream: streams(false, delta("half"), chat.Chunk{Err: cut})}
	second := &fake{name: secondary, stream: streams(false, delta("whole"), finish())}
	router, _ := newRouter(t, routing.DefaultOptions(), first, second)

	stream, err := router.Stream(t.Context(), route(primary, secondary), request())
	require.NoError(t, err)
	got := collect(t, stream.Chunks)
	require.Len(t, got, 2)
	assert.Equal(t, "half", got[0].Delta)
	require.ErrorIs(t, got[1].Err, cut)
	assert.Zero(t, second.calls())
}

func TestRouter_StreamAttemptTimeout(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.Retries = 0
	first := &fake{name: primary, stream: streams(true)} // never sends
	second := &fake{name: secondary, stream: streams(false, delta("hi"), finish())}
	router, _ := newRouter(t, opts, first, second)
	r := route(primary, secondary)
	r.AttemptTimeout = 20 * time.Millisecond

	stream, err := router.Stream(t.Context(), r, request())
	require.NoError(t, err)
	require.ErrorIs(t, stream.Attempts[0].Err, context.DeadlineExceeded)
	assert.Equal(t, secondary, stream.Provider)
	collect(t, stream.Chunks)
}

func TestRouter_StreamAttemptTimeoutOnlyForFirstChunk(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	first := &fake{name: primary, stream: func(ctx context.Context, _ int) (<-chan chat.Chunk, error) {
		out := make(chan chat.Chunk, 1)
		out <- delta("first")
		go func() {
			defer close(out)
			select {
			case <-release:
				out <- finish()
			case <-ctx.Done():
			}
		}()
		return out, nil
	}}
	router, _ := newRouter(t, routing.DefaultOptions(), first)
	r := route(primary)
	r.AttemptTimeout = 10 * time.Millisecond

	stream, err := router.Stream(t.Context(), r, request())
	require.NoError(t, err)
	assert.Equal(t, delta("first"), <-stream.Chunks)
	assert.Never(t, func() bool { return len(stream.Chunks) > 0 }, 5*r.AttemptTimeout, tick,
		"the attempt timeout must not cut a started stream")
	close(release)
	assert.Equal(t, []chat.Chunk{finish()}, collect(t, stream.Chunks))
}

func TestRouter_StreamIdleTimeout(t *testing.T) {
	t.Parallel()
	opts := routing.DefaultOptions()
	opts.StreamIdleTimeout = 20 * time.Millisecond
	first := &fake{name: primary, stream: streams(true, delta("first"))} // then silence
	router, _ := newRouter(t, opts, first)

	stream, err := router.Stream(t.Context(), route(primary), request())
	require.NoError(t, err)
	got := collect(t, stream.Chunks)
	require.Len(t, got, 2)
	providerErr, ok := errors.AsType[*provider.Error](got[1].Err)
	require.True(t, ok, "got %v", got[1].Err)
	assert.True(t, providerErr.Retryable)
	assert.ErrorContains(t, providerErr, "stream stalled")
}

func TestRouter_StreamAllFail(t *testing.T) {
	t.Parallel()
	first := &fake{name: primary, stream: streams(false, chat.Chunk{Err: status(primary, http.StatusServiceUnavailable)})}
	router, _ := newRouter(t, routing.DefaultOptions(), first)

	_, err := router.Stream(t.Context(), route(primary), request())
	_, ok := errors.AsType[*routing.ExhaustedError](err)
	require.True(t, ok, "got %v", err)
}

func TestRouter_StreamStopsWhenClientLeaves(t *testing.T) {
	t.Parallel()
	upstreamDone := make(chan struct{})
	first := &fake{name: primary, stream: func(ctx context.Context, call int) (<-chan chat.Chunk, error) {
		go func() {
			<-ctx.Done()
			close(upstreamDone)
		}()
		return streams(true, delta("first"), delta("second"))(ctx, call)
	}}
	router, _ := newRouter(t, routing.DefaultOptions(), first)
	ctx, cancel := context.WithCancel(t.Context())

	stream, err := router.Stream(ctx, route(primary), request())
	require.NoError(t, err)
	<-stream.Chunks
	cancel()
	select {
	case <-upstreamDone:
	case <-time.After(waitFor):
		t.Fatal("the upstream call was not cancelled")
	}
	collect(t, stream.Chunks) // and the stream closes
}

func TestRouter_StreamParentCancelBeforeFirstChunk(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	first := &fake{name: primary, stream: func(streamCtx context.Context, call int) (<-chan chat.Chunk, error) {
		cancel()
		return streams(true)(streamCtx, call)
	}}
	router, _ := newRouter(t, routing.DefaultOptions(), first)

	_, err := router.Stream(ctx, route(primary), request())
	require.ErrorIs(t, err, context.Canceled)
}
