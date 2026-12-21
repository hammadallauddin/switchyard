package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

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
	response, err := provider.StartStream(c.name, c.timeout, cancel, func() (*http.Response, error) {
		return c.post(ctx, request.Model, streamCall, toWire(request))
	})
	if err != nil {
		cancel()
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		defer cancel()
		defer func() { _ = response.Body.Close() }() // nothing to do if closing a read body fails
		return nil, c.statusError(response)
	}
	reader := sse.NewReader(response.Body)
	stop := func() {
		_ = response.Body.Close() // nothing to do if closing a read body fails
		cancel()
	}
	return provider.Relay(ctx, c.name, func() (chat.Chunk, bool, error) { return nextChunk(reader) }, stop), nil
}

// nextChunk reads and translates the next event.
func nextChunk(reader *sse.Reader) (chat.Chunk, bool, error) {
	event, err := reader.Next()
	if err != nil {
		return chat.Chunk{}, false, err
	}
	var wire generateResponse
	if err := json.Unmarshal([]byte(event.Data), &wire); err != nil {
		return chat.Chunk{}, false, fmt.Errorf("decode event: %w", err)
	}
	chunk, ok := chunkFromWire(wire)
	return chunk, ok, nil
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
