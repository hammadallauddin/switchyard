package sse

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriter_FlushesEachEvent(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	writer, err := NewWriter(recorder)
	require.NoError(t, err)

	require.NoError(t, writer.Data(map[string]string{"delta": "Hel"}))
	assert.True(t, recorder.Flushed, "the first event reaches the client at once")
	assert.Equal(t, "data: {\"delta\":\"Hel\"}\n\n", recorder.Body.String())

	require.NoError(t, writer.Data(map[string]string{"delta": "lo"}))
	require.NoError(t, writer.Done())
	assert.Equal(t, "data: {\"delta\":\"Hel\"}\n\ndata: {\"delta\":\"lo\"}\n\ndata: [DONE]\n\n", recorder.Body.String())
}

func TestNewWriter_SetsStreamingHeaders(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	_, err := NewWriter(recorder)
	require.NoError(t, err)
	assert.Equal(t, "text/event-stream", recorder.Header().Get("Content-Type"))
	assert.Equal(t, "no-cache", recorder.Header().Get("Cache-Control"))
	assert.Equal(t, "no", recorder.Header().Get("X-Accel-Buffering"), "nginx must not buffer the stream")
}

// plainWriter is a ResponseWriter that cannot flush.
type plainWriter struct{ header http.Header }

func (p *plainWriter) Header() http.Header { return p.header }

func (p *plainWriter) Write(b []byte) (int, error) { return len(b), nil }

func (p *plainWriter) WriteHeader(int) {}

func TestNewWriter_RequiresFlusher(t *testing.T) {
	t.Parallel()
	_, err := NewWriter(&plainWriter{header: http.Header{}})
	require.ErrorIs(t, err, ErrNotFlusher)
}

func TestWriter_DataRejectsUnencodableValues(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	writer, err := NewWriter(recorder)
	require.NoError(t, err)

	require.Error(t, writer.Data(make(chan int)))
	assert.Empty(t, recorder.Body.String(), "nothing is written for a value that cannot be encoded")
}

// brokenWriter fails every write, like a client that hung up.
type brokenWriter struct{ httptest.ResponseRecorder }

func (b *brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestWriter_ReportsWriteErrors(t *testing.T) {
	t.Parallel()
	writer, err := NewWriter(&brokenWriter{ResponseRecorder: *httptest.NewRecorder()})
	require.NoError(t, err)
	require.Error(t, writer.Data("x"))
	require.Error(t, writer.Done())
}
