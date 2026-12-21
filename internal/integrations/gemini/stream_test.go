package gemini

import (
	"context"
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

// streamServer serves events as SSE, then ends the stream the way finish
// says: "close" ends it cleanly, "abort" drops the connection, "hang" waits
// until the client goes and reports that on gone.
func streamServer(t *testing.T, events []string, finish string) (*Client, <-chan struct{}) {
	t.Helper()
	gone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1beta/models/"+testModel+":streamGenerateContent", r.URL.Path)
		assert.Equal(t, "sse", r.URL.Query().Get("alt"))
		assert.Equal(t, testKey, r.Header.Get(apiKeyHeader))
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		assert.True(t, ok)
		for _, event := range events {
			_, _ = io.WriteString(w, "data: "+event+"\r\n\r\n")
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
	return newTestClient(t, server.URL, 0), gone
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

func textEvent(text string) string {
	return `{"responseId": "r1", "candidates": [{"content": {"role": "model", "parts": [{"text": "` + text + `"}]}}]}`
}

// finalEvent finishes the answer; one line, as an SSE data field must be.
const finalEvent = `{"responseId": "r1", ` +
	`"candidates": [{"content": {"role": "model", "parts": [{"text": " world"}]}, "finishReason": "STOP"}], ` +
	`"usageMetadata": {"promptTokenCount": 4, "candidatesTokenCount": 3, "thoughtsTokenCount": 10}}`

func TestStream_ChunksInOrder(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), textEvent("lo"), finalEvent}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 3)
	assert.Equal(t, []string{"Hel", "lo", " world"}, []string{got[0].Delta, got[1].Delta, got[2].Delta})
	for _, chunk := range got {
		assert.NoError(t, chunk.Err)
	}
}

func TestStream_UsageOnFinalChunk(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), finalEvent}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.Empty(t, got[0].FinishReason)
	assert.Nil(t, got[0].Usage)
	assert.Equal(t, chat.FinishStop, got[1].FinishReason)
	assert.Equal(t, &chat.Usage{PromptTokens: 4, CompletionTokens: 13, ReasoningTokens: 10}, got[1].Usage)
}

func TestStream_SkipsThoughtsAndEmptyEvents(t *testing.T) {
	t.Parallel()
	thought := `{"candidates": [{"content": {"parts": [{"text": "thinking...", "thought": true}]}}]}`
	usageOnly := `{"usageMetadata": {"promptTokenCount": 4}}`
	client, _ := streamServer(t, []string{thought, usageOnly, textEvent("Hel"), finalEvent}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2, "events with nothing to say send no chunk")
	assert.Equal(t, "Hel", got[0].Delta)
}

func TestStream_PromptBlocked(t *testing.T) {
	t.Parallel()
	blocked := `{"promptFeedback": {"blockReason": "SAFETY"}, "usageMetadata": {"promptTokenCount": 4}}`
	client, _ := streamServer(t, []string{blocked}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 1)
	assert.Equal(t, chat.FinishContentFilter, got[0].FinishReason)
	assert.Equal(t, &chat.Usage{PromptTokens: 4}, got[0].Usage)
	assert.NoError(t, got[0].Err)
}

func TestStream_HTTPErrorBeforeStream(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusTooManyRequests, nil, quotaExceeded)

	chunks, err := client.Stream(t.Context(), sayHi())

	assert.Nil(t, chunks)
	providerErr := requireProviderError(t, err)
	assert.True(t, providerErr.Retryable)
	assert.Equal(t, 17*time.Second, providerErr.RetryAfter)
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

func TestStream_EndWithoutFinishIsAnError(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel")}, "close")

	chunks, err := client.Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	require.ErrorIs(t, got[1].Err, io.ErrUnexpectedEOF)
	assert.True(t, requireProviderError(t, got[1].Err).Retryable)
}

func TestStream_MalformedEventIsAnError(t *testing.T) {
	t.Parallel()
	client, _ := streamServer(t, []string{textEvent("Hel"), `{"candidates": "nope"}`}, "close")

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
		t.Fatal("the request to Gemini was not cancelled")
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
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a client leaving only after the body is read
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	_, err := newTestClient(t, server.URL, 50*time.Millisecond).Stream(t.Context(), sayHi())

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, requireProviderError(t, err).Retryable)
}

func TestStream_TimeoutDoesNotCutALongAnswer(t *testing.T) {
	t.Parallel()
	const timeout = 50 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		assert.True(t, ok)
		_, _ = io.WriteString(w, "data: "+textEvent("Hel")+"\n\n")
		flusher.Flush()
		select { // the answer goes on well past the timeout
		case <-time.After(4 * timeout):
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: "+finalEvent+"\n\n")
	}))
	t.Cleanup(server.Close)

	chunks, err := newTestClient(t, server.URL, timeout).Stream(t.Context(), sayHi())

	require.NoError(t, err)
	got := collect(t, chunks)
	require.Len(t, got, 2)
	assert.Equal(t, chat.FinishStop, got[1].FinishReason)
}

func TestStream_RequestErrors(t *testing.T) {
	t.Parallel()
	_, err := newTestClient(t, "http://bad host", 0).Stream(t.Context(), sayHi())
	assert.False(t, requireProviderError(t, err).Retryable)
}
