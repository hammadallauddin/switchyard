package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

const (
	waitFor = 2 * time.Second
	tick    = 10 * time.Millisecond
)

// Events of an Anthropic stream, as data; the fake server names each
// event after its type field, as Anthropic does.
const (
	messageStart = `{"type": "message_start", "message": {"id": "msg_1", "model": "claude-sonnet-5-5", ` +
		`"content": [], "usage": {"input_tokens": 10, "cache_read_input_tokens": 20, "output_tokens": 1}}}`
	blockStart = `{"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}`
	ping       = `{"type": "ping"}`
	thinking   = `{"type": "content_block_delta", "index": 0, "delta": {"type": "thinking_delta", "thinking": "hmm"}}`
	blockStop  = `{"type": "content_block_stop", "index": 0}`
	finishTurn = `{"type": "message_delta", "delta": {"stop_reason": "end_turn"}, "usage": {"output_tokens": 12}}`
	noStop     = `{"type": "message_delta", "delta": {}, "usage": {"output_tokens": 2}}`
	messageEnd = `{"type": "message_stop"}`
)

func text(delta string) string {
	return `{"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "` + delta + `"}}`
}

func errorEvent(errorType string) string {
	return `{"type": "error", "error": {"type": "` + errorType + `", "message": "trouble"}}`
}

// streamServer checks the request asks for a stream, serves events, then
// ends the way finish says: "close" ends cleanly, "abort" drops the
// connection, "hang" waits until the client goes and reports that on gone.
func streamServer(t *testing.T, events []string, finish string) (*Client, <-chan struct{}) {
	t.Helper()
	gone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a client leaving only after the body is read
		assert.Equal(t, true, body["stream"])
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		assert.True(t, ok)
		for _, event := range events {
			var head struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal([]byte(event), &head) // a malformed event goes out unnamed
			_, _ = io.WriteString(w, "event: "+head.Type+"\ndata: "+event+"\n\n")
			flusher.Flush()
		}
		switch finish {
		case "abort":
			panic(http.ErrAbortHandler)
		case "hang":
			<-r.Context().Done()
			close(gone)
		}
	}))
	t.Cleanup(server.Close)
	return newTestClient(t, server.URL, 0), gone
}

func collect(t *testing.T, chunks <-chan chat.Chunk) []chat.Chunk {
	t.Helper()
	var got []chat.Chunk
	timeout := time.After(waitFor)
	for {
		select {
		case chunk, open := <-chunks:
			if !open {
				return got
			}
			got = append(got, chunk)
		case <-timeout:
			t.Fatal("the stream did not close")
		}
	}
}

func TestStream_TranslatesEvents(t *testing.T) {
	t.Parallel()
	events := []string{
		messageStart, blockStart, ping, thinking, text("Hel"), text("lo"), blockStop, noStop, finishTurn, messageEnd,
	}
	client, _ := streamServer(t, events, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	assert.Equal(t, []chat.Chunk{
		{Delta: "Hel"},
		{Delta: "lo"},
		{FinishReason: chat.FinishStop, Usage: &chat.Usage{PromptTokens: 30, CompletionTokens: 12}},
	}, collect(t, chunks), "pings, block markers and thinking send nothing; usage rides on the finish")
}

func TestStream_RefusalIsContentFilter(t *testing.T) {
	t.Parallel()
	refusal := `{"type": "message_delta", "delta": {"stop_reason": "refusal"}, "usage": {"output_tokens": 3}}`
	client, _ := streamServer(t, []string{messageStart, text("I"), refusal}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.Equal(t, chat.FinishContentFilter, got[1].FinishReason)
}

func TestStream_HTTPErrorBeforeStream(t *testing.T) {
	t.Parallel()
	client := replyWith(t, 529, nil, overloaded)

	chunks, err := client.Stream(t.Context(), sayHi())

	assert.Nil(t, chunks)
	providerErr := requireProviderError(t, err)
	assert.Equal(t, 529, providerErr.Status)
	assert.True(t, providerErr.Retryable)
}

func TestStream_ErrorEvent(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"overloaded_error":      true,
		"api_error":             true,
		"rate_limit_error":      true,
		"invalid_request_error": false,
	}
	for errorType, retryable := range tests {
		t.Run(errorType, func(t *testing.T) {
			t.Parallel()
			client, _ := streamServer(t, []string{messageStart, text("Hel"), errorEvent(errorType)}, "close")

			chunks, err := client.Stream(t.Context(), sayHi())

			require.NoError(t, err)
			got := collect(t, chunks)
			require.Len(t, got, 2)
			providerErr := requireProviderError(t, got[1].Err)
			assert.Equal(t, retryable, providerErr.Retryable)
			assert.Contains(t, providerErr.Error(), errorType+": trouble")
		})
	}
}

func TestStream_MidStreamDropRetryable(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{messageStart, text("Hel")}, "abort")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.True(t, requireProviderError(t, got[1].Err).Retryable)
}

func TestStream_EndWithoutStopReasonIsAnError(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{messageStart, text("Hel"), messageEnd}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	require.ErrorIs(t, got[1].Err, io.ErrUnexpectedEOF)
}

func TestStream_MalformedEventIsAnError(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{messageStart, `{"type": 7}`}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 1)
	assert.False(t, requireProviderError(t, got[0].Err).Retryable)
}

func TestStream_ContextCancelStops(t *testing.T) {
	t.Parallel()
	client, gone := streamServer(t, []string{messageStart, text("Hel")}, "hang")
	ctx, cancel := context.WithCancel(t.Context())

	chunks, err := client.Stream(ctx, sayHi())
	require.NoError(t, err)
	first := <-chunks
	assert.Equal(t, "Hel", first.Delta)
	cancel()

	select {
	case <-gone:
	case <-time.After(waitFor):
		t.Fatal("the request to Anthropic was not cancelled")
	}
	assert.Eventually(t, func() bool {
		select {
		case _, open := <-chunks:
			return !open
		default:
			return false
		}
	}, waitFor, tick, "the channel closes after cancel")
}

func TestStream_TimeoutBeforeAnswerRetryable(t *testing.T) {
	t.Parallel()
	_, err := newTestClient(t, hangingServer(t), 50*time.Millisecond).Stream(t.Context(), sayHi())

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, requireProviderError(t, err).Retryable)
}

func TestStream_RequestErrors(t *testing.T) {
	t.Parallel()
	_, err := newTestClient(t, "http://bad host", 0).Stream(t.Context(), sayHi())
	assert.False(t, requireProviderError(t, err).Retryable)
}
