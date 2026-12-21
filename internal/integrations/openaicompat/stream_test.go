package openaicompat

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

// Events of a typical OpenAI stream, in order.
const (
	roleEvent   = `{"id": "c1", "model": "gpt-5-mini", "choices": [{"delta": {"role": "assistant", "content": ""}}]}`
	finishEvent = `{"id": "c1", "choices": [{"delta": {}, "finish_reason": "length"}]}`
	usageEvent  = `{"id": "c1", "choices": [], "usage": {"prompt_tokens": 4, "completion_tokens": 30, ` +
		`"completion_tokens_details": {"reasoning_tokens": 20}}}`
	doneEvent = "[DONE]"
)

func textEvent(text string) string {
	return `{"id": "c1", "choices": [{"delta": {"content": "` + text + `"}, "finish_reason": null}]}`
}

// streamServer checks the request asks for a stream with usage, serves
// events as SSE, then ends the way finish says: "close" ends cleanly,
// "abort" drops the connection, "hang" waits until the client goes and
// reports that on gone.
func streamServer(t *testing.T, events []string, finish string) (*Client, <-chan struct{}) {
	t.Helper()
	gone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, true, body["stream"])
		assert.Equal(t, map[string]any{"include_usage": true}, body["stream_options"])
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		assert.True(t, ok)
		for _, event := range events {
			_, _ = io.WriteString(w, "data: "+event+"\n\n")
			flusher.Flush()
		}
		switch finish {
		case "abort":
			panic(http.ErrAbortHandler)
		case "hang":
			_, _ = io.Copy(io.Discard, r.Body) // the server notices a client leaving only after the body is read
			<-r.Context().Done()
			close(gone)
		}
	}))
	t.Cleanup(server.Close)
	return clientFor(t, server.URL, 0), gone
}

// collect reads chunks until the channel closes.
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

func deltas(chunks []chat.Chunk) []string {
	texts := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		texts = append(texts, chunk.Delta)
	}
	return texts
}

func TestStream_ChunksInOrder(t *testing.T) {
	t.Parallel()
	events := []string{roleEvent, textEvent("Hel"), textEvent("lo"), finishEvent, usageEvent, doneEvent}
	client, _ := streamServer(t, events, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	assert.Equal(t, []string{"Hel", "lo", ""}, deltas(got), "the empty role event sends nothing")
	for _, chunk := range got {
		assert.NoError(t, chunk.Err)
	}
}

func TestStream_UsageOnFinalChunk(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), finishEvent, usageEvent, doneEvent}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.Empty(t, got[0].FinishReason)
	assert.Nil(t, got[0].Usage)
	assert.Equal(t, chat.FinishLength, got[1].FinishReason)
	assert.Equal(t, &chat.Usage{PromptTokens: 4, CompletionTokens: 30, ReasoningTokens: 20}, got[1].Usage)
}

func TestStream_ServerWithoutUsageStillFinishes(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), finishEvent, doneEvent}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.Equal(t, chat.FinishLength, got[1].FinishReason)
	assert.Nil(t, got[1].Usage)
	assert.NoError(t, got[1].Err)
}

func TestStream_FinishWithoutDoneStillFinishes(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), finishEvent, usageEvent}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.Equal(t, chat.FinishLength, got[1].FinishReason)
	assert.NoError(t, got[1].Err)
}

func TestStream_HTTPErrorBeforeStream(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusTooManyRequests, map[string]string{"Retry-After": "3"},
		`{"error": {"message": "Rate limit reached", "type": "rate_limit_exceeded"}}`)

	chunks, err := client.Stream(t.Context(), sayHi())

	assert.Nil(t, chunks)
	providerErr := requireProviderError(t, err)
	assert.True(t, providerErr.Retryable)
	assert.Equal(t, 3*time.Second, providerErr.RetryAfter)
}

func TestStream_MidStreamErrorChunk(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel")}, "abort")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.Equal(t, "Hel", got[0].Delta)
	assert.True(t, requireProviderError(t, got[1].Err).Retryable, "a dropped connection is retryable")
}

func TestStream_DoneWithoutFinishIsAnError(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), doneEvent}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	require.ErrorIs(t, got[1].Err, io.ErrUnexpectedEOF)
	assert.True(t, requireProviderError(t, got[1].Err).Retryable)
}

func TestStream_MalformedEventIsAnError(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), `{"choices": "nope"}`}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.False(t, requireProviderError(t, got[1].Err).Retryable)
}

func TestStream_ContextCancelStops(t *testing.T) {
	t.Parallel()
	client, gone := streamServer(t, []string{textEvent("Hel")}, "hang")
	ctx, cancel := context.WithCancel(t.Context())

	chunks, err := client.Stream(ctx, sayHi())
	require.NoError(t, err)
	first := <-chunks
	assert.Equal(t, "Hel", first.Delta)
	cancel()

	select {
	case <-gone:
	case <-time.After(waitFor):
		t.Fatal("the request to the server was not cancelled")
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

func TestStream_RequestErrors(t *testing.T) {
	t.Parallel()
	_, err := clientFor(t, "http://bad host", 0).Stream(t.Context(), sayHi())
	assert.False(t, requireProviderError(t, err).Retryable)
}

func TestStream_TimeoutBeforeAnswerRetryable(t *testing.T) {
	t.Parallel()
	_, err := clientFor(t, hangingServer(t), 50*time.Millisecond).Stream(t.Context(), sayHi())

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, requireProviderError(t, err).Retryable)
}
