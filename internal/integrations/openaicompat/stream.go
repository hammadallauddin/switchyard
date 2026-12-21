package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/infra/sse"
)

// doneData marks the end of an OpenAI stream.
const doneData = "[DONE]"

// Stream asks for a streamed chat completion, with usage, and sends the
// answer as it arrives. The config timeout bounds the wait for the server
// to start answering, not the whole answer. An error before the stream
// starts is returned; one during it arrives as a final chunk with Err set.
// The channel closes when the answer finishes, fails or ctx is cancelled.
func (c *Client) Stream(ctx context.Context, request chat.Request) (<-chan chat.Chunk, error) {
	body := toWire(request, c.openAI)
	body.Stream = true
	body.StreamOptions = &streamOptions{IncludeUsage: true}
	ctx, cancel := context.WithCancel(ctx)
	response, err := provider.StartStream(c.name, c.timeout, cancel, func() (*http.Response, error) {
		return c.send(ctx, body)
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
	decoder := &streamDecoder{reader: sse.NewReader(response.Body)}
	stop := func() {
		_ = response.Body.Close() // nothing to do if closing a read body fails
		cancel()
	}
	return provider.Relay(ctx, c.name, decoder.next, stop), nil
}

// streamDecoder turns OpenAI events into chunks. OpenAI sends the finish
// reason, then a usage-only chunk, then [DONE]; the decoder holds the
// finish reason so one final chunk carries both. A server that sends no
// usage, or ends without [DONE] after finishing, still finishes cleanly.
type streamDecoder struct {
	reader *sse.Reader
	finish chat.FinishReason
	usage  *chat.Usage
}

func (d *streamDecoder) next() (chat.Chunk, bool, error) {
	event, err := d.reader.Next()
	if errors.Is(err, io.EOF) && d.finish != "" || err == nil && event.Data == doneData {
		return d.final()
	}
	if err != nil {
		return chat.Chunk{}, false, err
	}
	var wire streamChunk
	if err := json.Unmarshal([]byte(event.Data), &wire); err != nil {
		return chat.Chunk{}, false, fmt.Errorf("decode event: %w", err)
	}
	if wire.Usage != nil {
		usage := toUsage(*wire.Usage)
		d.usage = &usage
	}
	if len(wire.Choices) == 0 {
		return chat.Chunk{}, false, nil
	}
	choice := wire.Choices[0]
	if choice.FinishReason != "" {
		d.finish = mapFinishReason(choice.FinishReason)
	}
	return chat.Chunk{Delta: choice.Delta.Content}, choice.Delta.Content != "", nil
}

// final is the finishing chunk, or an error if no finish reason came.
func (d *streamDecoder) final() (chat.Chunk, bool, error) {
	if d.finish == "" {
		return chat.Chunk{}, false, fmt.Errorf("stream ended before the answer finished: %w", io.ErrUnexpectedEOF)
	}
	return chat.Chunk{FinishReason: d.finish, Usage: d.usage}, true, nil
}
