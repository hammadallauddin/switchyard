package sse

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// doneData is the data of the OpenAI-style end-of-stream event.
const doneData = "[DONE]"

// ErrNotFlusher reports a ResponseWriter that cannot flush, so events would
// sit in a buffer instead of reaching the client.
var ErrNotFlusher = errors.New("response writer cannot flush")

// Writer streams events to an HTTP client, flushing each one.
type Writer struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

// NewWriter prepares w for streaming: it sets the event-stream headers and
// tells proxies such as nginx not to buffer. It fails if w cannot flush.
func NewWriter(w http.ResponseWriter) (*Writer, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, ErrNotFlusher
	}
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("X-Accel-Buffering", "no")
	return &Writer{w: w, flusher: flusher}, nil
}

// Data writes v as one JSON data event and flushes it.
func (w *Writer) Data(v any) error {
	encoded, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	return w.write(encoded)
}

// Done writes the [DONE] event that ends an OpenAI-style stream.
func (w *Writer) Done() error {
	return w.write([]byte(doneData))
}

// write sends one data event and flushes it. The parts are written in
// turn rather than joined: net/http buffers them, and nothing is copied.
func (w *Writer) write(data []byte) error {
	for _, part := range [][]byte{[]byte("data: "), data, []byte("\n\n")} {
		if _, err := w.w.Write(part); err != nil {
			return fmt.Errorf("write event: %w", err)
		}
	}
	w.flusher.Flush()
	return nil
}
