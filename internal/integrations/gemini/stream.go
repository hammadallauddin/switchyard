package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/infra/sse"
)

// streamCall is the streaming method, asking for server-sent events.
const streamCall = "streamGenerateContent?alt=sse"

// Stream calls streamGenerateContent and sends the answer as it arrives.
// The config timeout bounds the wait for Gemini to start answering, not
// the whole answer. An error before the stream starts is returned; one
// during it arrives as a final chunk with Err set. The channel closes when
// the answer finishes, fails or ctx is cancelled.
func (c *Client) Stream(ctx context.Context, request chat.Request) (<-chan chat.Chunk, error) {
	ctx, cancel := context.WithCancel(ctx)
	response, err := c.open(ctx, cancel, request) //nolint:bodyclose // relay closes it when the stream ends
	if err != nil {
		cancel()
		return nil, err
	}
	chunks := make(chan chat.Chunk)
	go c.relay(ctx, cancel, response.Body, chunks)
	return chunks, nil
}

// open starts the streaming call and checks its status.
func (c *Client) open(ctx context.Context, cancel context.CancelFunc, request chat.Request) (*http.Response, error) {
	var timedOut atomic.Bool
	if c.timeout > 0 {
		timer := time.AfterFunc(c.timeout, func() {
			timedOut.Store(true)
			cancel()
		})
		defer timer.Stop()
	}
	response, err := c.post(ctx, request.Model, streamCall, toWire(request))
	if err != nil {
		if timedOut.Load() {
			return nil, &provider.Error{
				Provider:  c.name,
				Retryable: true,
				Err:       fmt.Errorf("no answer within %s: %w", c.timeout, context.DeadlineExceeded),
			}
		}
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		defer func() { _ = response.Body.Close() }() // nothing to do if closing a read body fails
		return nil, c.statusError(response)
	}
	return response, nil
}

// relay turns server-sent events into chunks until the answer finishes.
// A stream that ends before a finish reason is an error: the answer may be
// incomplete.
func (c *Client) relay(ctx context.Context, cancel context.CancelFunc, body io.ReadCloser, chunks chan<- chat.Chunk) {
	defer close(chunks)
	defer cancel()
	defer func() { _ = body.Close() }() // nothing to do if closing a read body fails
	reader := sse.NewReader(body)
	for {
		event, err := reader.Next()
		if errors.Is(err, io.EOF) {
			err = fmt.Errorf("stream ended before the answer finished: %w", io.ErrUnexpectedEOF)
		}
		if err != nil {
			send(ctx, chunks, chat.Chunk{Err: provider.Classify(c.name, err)})
			return
		}
		var wire generateResponse
		if err := json.Unmarshal([]byte(event.Data), &wire); err != nil {
			send(ctx, chunks, chat.Chunk{Err: provider.Classify(c.name, fmt.Errorf("decode event: %w", err))})
			return
		}
		chunk, ok := chunkFromWire(wire)
		if !ok {
			continue
		}
		if !send(ctx, chunks, chunk) || chunk.FinishReason != "" {
			return
		}
	}
}

// send delivers chunk unless ctx is cancelled first.
func send(ctx context.Context, chunks chan<- chat.Chunk, chunk chat.Chunk) bool {
	select {
	case chunks <- chunk:
		return true
	case <-ctx.Done():
		return false
	}
}

// chunkFromWire translates one streamed event. Events with no answer text
// and no finish reason (thoughts, usage-only updates) give no chunk. Usage
// rides on the finishing chunk; a blocked prompt finishes at once with
// content_filter.
func chunkFromWire(wire generateResponse) (chat.Chunk, bool) {
	if wire.PromptFeedback != nil && wire.PromptFeedback.BlockReason != "" {
		usage := toUsage(wire.UsageMetadata)
		return chat.Chunk{FinishReason: chat.FinishContentFilter, Usage: &usage}, true
	}
	if len(wire.Candidates) == 0 {
		return chat.Chunk{}, false
	}
	first := wire.Candidates[0]
	chunk := chat.Chunk{Delta: answerText(first.Content.Parts)}
	if first.FinishReason != "" {
		usage := toUsage(wire.UsageMetadata)
		chunk.FinishReason = mapFinishReason(first.FinishReason)
		chunk.Usage = &usage
	}
	return chunk, chunk.Delta != "" || chunk.FinishReason != ""
}
