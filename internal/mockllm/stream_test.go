package mockllm

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const doneMarker = "[DONE]"

// streamFrom posts body to path and returns the data lines of the SSE
// response, and the read error that ended it (nil on a clean end).
func streamFrom(t *testing.T, baseURL, path, body string) ([]string, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+path, strings.NewReader(body))
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))

	var events []string
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			events = append(events, data)
		}
	}
	return events, scanner.Err()
}

const geminiStreamPath = "/v1beta/models/gemini-3.6-flash:streamGenerateContent?alt=sse"

func geminiBody() string {
	return `{"contents": [{"role": "user", "parts": [{"text": "abcdefgh"}]}]}`
}

func openAIBody(includeUsage bool) string {
	usage := ""
	if includeUsage {
		usage = `, "stream_options": {"include_usage": true}`
	}
	return `{"model": "llama3.2", "stream": true, "messages": [{"role": "user", "content": "abcdefgh"}]` + usage + `}`
}

func TestGemini_StreamGenerateContent(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	events, err := streamFrom(t, baseURL, geminiStreamPath, geminiBody())

	require.NoError(t, err)
	require.Len(t, events, 4, `"Hello from the mock" streams one word per event`)
	var text strings.Builder
	var last geminiResponse
	for _, event := range events {
		var chunk geminiResponse
		require.NoError(t, json.Unmarshal([]byte(event), &chunk))
		text.WriteString(chunk.Candidates[0].Content.Parts[0].Text)
		last = chunk
	}
	assert.Equal(t, testReply, text.String())
	assert.Equal(t, "STOP", last.Candidates[0].FinishReason, "only the last event finishes")
	assert.Equal(t, &geminiUsage{PromptTokenCount: 2, CandidatesTokenCount: 5, TotalTokenCount: 7}, last.UsageMetadata)
	assert.Equal(t, 1, requestCounts(t, baseURL).ByModel["gemini-3.6-flash"])
}

func TestOpenAI_StreamChatCompletions(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	events, err := streamFrom(t, baseURL, "/v1/chat/completions", openAIBody(true))

	require.NoError(t, err)
	require.Len(t, events, 7, "4 content chunks, a finish chunk, a usage chunk and [DONE]")
	assert.Equal(t, doneMarker, events[6])
	var text strings.Builder
	for _, event := range events[:4] {
		var chunk openAIChunk
		require.NoError(t, json.Unmarshal([]byte(event), &chunk))
		assert.Equal(t, "chat.completion.chunk", chunk.Object)
		assert.Nil(t, chunk.Choices[0].FinishReason)
		text.WriteString(chunk.Choices[0].Delta.Content)
	}
	assert.Equal(t, testReply, text.String())

	var finish, usage openAIChunk
	require.NoError(t, json.Unmarshal([]byte(events[4]), &finish))
	require.NoError(t, json.Unmarshal([]byte(events[5]), &usage))
	require.NotNil(t, finish.Choices[0].FinishReason)
	assert.Equal(t, "stop", *finish.Choices[0].FinishReason)
	assert.Empty(t, usage.Choices)
	assert.Equal(t, &openAIUsage{PromptTokens: 2, CompletionTokens: 5, TotalTokens: 7}, usage.Usage)
}

func TestOpenAI_StreamWithoutUsage(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	events, err := streamFrom(t, baseURL, "/v1/chat/completions", openAIBody(false))

	require.NoError(t, err)
	require.Len(t, events, 6, "no usage chunk unless stream_options.include_usage is set")
	assert.Equal(t, doneMarker, events[5])
}

func TestFault_CutAfterChunks(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{CutAfterChunks: 2, Times: 1})

	events, err := streamFrom(t, baseURL, "/v1/chat/completions", openAIBody(true))

	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "the connection drops mid-stream")
	assert.Len(t, events, 2)
	assert.NotContains(t, events, doneMarker)
}

func TestFault_StatusBeforeStream(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Status: http.StatusServiceUnavailable, Times: 1})

	url := baseURL + geminiStreamPath
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(geminiBody()))
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()

	assert.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
}

func TestStream_ChunkDelay(t *testing.T) {
	t.Parallel()
	const delay = 20 * time.Millisecond
	server := httptest.NewServer(NewServer(Config{Reply: testReply, ChunkDelay: delay}).Handler())
	t.Cleanup(server.Close)

	started := time.Now()
	events, err := streamFrom(t, server.URL, geminiStreamPath, geminiBody())

	require.NoError(t, err)
	require.Len(t, events, 4)
	assert.GreaterOrEqual(t, time.Since(started), 3*delay, "a pause between each of the four chunks")
}

func TestStream_EndsWhenTheClientLeaves(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(NewServer(Config{Reply: testReply, ChunkDelay: time.Hour}).Handler())
	t.Cleanup(server.Close)
	url := server.URL + geminiStreamPath
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(geminiBody()))
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)

	reader := bufio.NewReader(response.Body)
	first, err := reader.ReadString('\n')
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(first, "data: "))
	require.NoError(t, response.Body.Close(), "hanging up ends the hour-long pause")
}

func TestPieces(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"Hello ", "from ", "the ", "mock"}, pieces(testReply))
	assert.Equal(t, []string{""}, pieces(""), "an empty reply still streams one event")
}

// plainWriter is a ResponseWriter that cannot flush.
type plainWriter struct {
	header http.Header
	status int
}

func (p *plainWriter) Header() http.Header         { return p.header }
func (p *plainWriter) Write(b []byte) (int, error) { return len(b), nil }
func (p *plainWriter) WriteHeader(status int)      { p.status = status }

func TestStreamEvents_RequiresFlusher(t *testing.T) {
	t.Parallel()
	writer := &plainWriter{header: http.Header{}}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)

	NewServer(Config{}).streamEvents(writer, request, Fault{}, []any{"x"}, true)

	assert.Equal(t, http.StatusInternalServerError, writer.status)
}

func TestStreamEvents_StopsAtAnUnencodableEvent(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)

	NewServer(Config{}).streamEvents(recorder, request, Fault{}, []any{"first", make(chan int)}, true)

	assert.Equal(t, "data: \"first\"\n\n", recorder.Body.String(), "nothing after the bad event, not even [DONE]")
}
