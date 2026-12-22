package llm

import (
	"bufio"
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

func (p *plainWriter) Header() http.Header { return p.header }

func (p *plainWriter) Write(b []byte) (int, error) { return len(b), nil }

func (p *plainWriter) WriteHeader(status int) { p.status = status }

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
