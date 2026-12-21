package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// Next yields a stream's next chunk. ok is false for an event with nothing
// to send (a keep-alive, a usage-only update). At the end of the stream it
// returns io.EOF.
type Next func() (chunk chat.Chunk, ok bool, err error)

// StartStream sends a streaming request with startRequest. timeout (0 means none)
// bounds only the wait for the response to start, so a long answer is not
// cut off; when it passes, cancel is called and a retryable *Error is
// returned. Checking the response status is left to the caller.
func StartStream(name string, timeout time.Duration, cancel context.CancelFunc,
	startRequest func() (*http.Response, error),
) (*http.Response, error) {
	var timedOut atomic.Bool
	if timeout > 0 {
		timer := time.AfterFunc(timeout, func() {
			timedOut.Store(true)
			cancel()
		})
		defer timer.Stop()
	}
	response, err := startRequest()
	if err != nil && timedOut.Load() {
		return nil, &Error{
			Provider:  name,
			Retryable: true,
			Err:       fmt.Errorf("no answer within %s: %w", timeout, context.DeadlineExceeded),
		}
	}
	return response, err
}

// Relay sends the chunks next yields until one carries a finish reason.
// A failure, including an end before any finish reason (the answer may be
// incomplete), is sent as a final chunk whose Err is a *Error. When ctx is
// done Relay stops without sending more. Either way it then calls stop,
// which should close the response body and cancel the request, and closes
// the channel.
func Relay(ctx context.Context, name string, next Next, stop func()) <-chan chat.Chunk {
	chunks := make(chan chat.Chunk)
	go func() {
		defer close(chunks)
		defer stop()
		for {
			chunk, hasChunk, err := next()
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("stream ended before the answer finished: %w", io.ErrUnexpectedEOF)
			}
			if err != nil {
				send(ctx, chunks, chat.Chunk{Err: Classify(name, err)})
				return
			}
			if !hasChunk {
				continue
			}
			if !send(ctx, chunks, chunk) || chunk.FinishReason != "" {
				return
			}
		}
	}()
	return chunks
}

// send delivers chunk unless ctx is done first. The check before select
// matters: once ctx is done, select would still pick a ready receiver half
// the time.
func send(ctx context.Context, chunks chan<- chat.Chunk, chunk chat.Chunk) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case chunks <- chunk:
		return true
	case <-ctx.Done():
		return false
	}
}
