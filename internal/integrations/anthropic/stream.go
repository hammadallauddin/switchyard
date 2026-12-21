package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/infra/sse"
)

// streamEvent holds the fields of every stream event type this adapter
// reads; the type field says which apply.
type streamEvent struct {
	Type    string           `json:"type"`
	Message *messageResponse `json:"message"` // message_start
	Delta   struct {
		Type       string `json:"type"` // content_block_delta: text_delta, thinking_delta, ...
		Text       string `json:"text"`
		StopReason string `json:"stop_reason"` // message_delta
	} `json:"delta"`
	Usage *usage   `json:"usage"` // message_delta
	Error apiError `json:"error"` // error
}

// Stream calls the Messages API with stream: true and sends the answer as
// it arrives. The config timeout bounds the wait for Anthropic to start
// answering, not the whole answer. An error before the stream starts is
// returned; one during it, including an error event, arrives as a final
// chunk with Err set. The channel closes when the answer finishes, fails
// or ctx is cancelled.
func (c *Client) Stream(ctx context.Context, request chat.Request) (<-chan chat.Chunk, error) {
	body := toWire(request)
	body.Stream = true
	ctx, cancel := context.WithCancel(ctx)
	response, err := provider.StartStream(c.name, c.timeout, cancel, func() (*http.Response, error) {
		return c.post(ctx, body)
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
	decoder := &streamDecoder{name: c.name, reader: sse.NewReader(response.Body)}
	stop := func() {
		_ = response.Body.Close() // nothing to do if closing a read body fails
		cancel()
	}
	return provider.Relay(ctx, c.name, decoder.next, stop), nil
}

// streamDecoder turns Anthropic events into chunks. The prompt's usage
// arrives in message_start and the stop reason with the output tokens in
// message_delta, which becomes the finishing chunk.
type streamDecoder struct {
	name   string
	reader *sse.Reader
	prompt int
}

func (d *streamDecoder) next() (chat.Chunk, bool, error) {
	raw, err := d.reader.Next()
	if err != nil {
		return chat.Chunk{}, false, err
	}
	var event streamEvent
	if err := json.Unmarshal([]byte(raw.Data), &event); err != nil {
		return chat.Chunk{}, false, fmt.Errorf("decode event: %w", err)
	}
	switch event.Type {
	case "message_start":
		if event.Message != nil {
			d.prompt = event.Message.Usage.toChat().PromptTokens
		}
	case "content_block_delta":
		if event.Delta.Type == "text_delta" && event.Delta.Text != "" {
			return chat.Chunk{Delta: event.Delta.Text}, true, nil
		}
	case "message_delta":
		return d.finish(event)
	case "error":
		return chat.Chunk{}, false, d.eventError(event.Error)
	}
	return chat.Chunk{}, false, nil // pings, block markers, thinking, message_stop
}

// finish builds the finishing chunk from a message_delta. A message_delta
// without a stop reason sends nothing.
func (d *streamDecoder) finish(event streamEvent) (chat.Chunk, bool, error) {
	if event.Delta.StopReason == "" {
		return chat.Chunk{}, false, nil
	}
	usage := chat.Usage{PromptTokens: d.prompt}
	if event.Usage != nil {
		usage.CompletionTokens = event.Usage.OutputTokens
	}
	return chat.Chunk{FinishReason: mapStopReason(event.Delta.StopReason), Usage: &usage}, true, nil
}

// eventError turns an error event into a *provider.Error. An event has no
// HTTP status, so retryability comes from the error type: overload,
// server and rate-limit errors are worth retrying elsewhere.
func (d *streamDecoder) eventError(apiErr apiError) error {
	retryable := false
	switch apiErr.Type {
	case "overloaded_error", "api_error", "rate_limit_error":
		retryable = true
	}
	return &provider.Error{
		Provider:  d.name,
		Retryable: retryable,
		Err:       fmt.Errorf("%w: %s", errAPI, apiErr.detail("stream error")),
	}
}
