// Package sse reads and writes server-sent events: the reader parses the
// streams LLM providers send, the writer streams answers to clients. Only
// the event and data fields matter here; id and retry are ignored.
package sse

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

const (
	// maxLineBytes bounds one line of a stream, so a broken or hostile
	// upstream cannot make the reader buffer without limit.
	maxLineBytes = 1 << 20
	// initialBufferBytes is the reader's starting line buffer.
	initialBufferBytes = 64 << 10
)

// Event is one server-sent event. Data joins multi-line data with "\n".
type Event struct {
	Name string
	Data string
}

// Reader reads events from a stream.
type Reader struct {
	scanner *bufio.Scanner
}

// NewReader returns a Reader over r.
func NewReader(r io.Reader) *Reader {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, initialBufferBytes), maxLineBytes)
	return &Reader{scanner: scanner}
}

// Next returns the next event. At the end of the stream it returns io.EOF,
// after dispatching a last event that lacks its closing blank line. A read
// error is returned as is and drops the half-read event.
func (r *Reader) Next() (Event, error) {
	var event Event
	var data []string
	pending := false
	for r.scanner.Scan() {
		line := r.scanner.Text() // ScanLines also strips a trailing \r
		if line == "" {
			if pending {
				event.Data = strings.Join(data, "\n")
				return event, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // a comment, often a keep-alive
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event.Name, pending = value, true
		case "data":
			data, pending = append(data, value), true
		}
	}
	if err := r.scanner.Err(); err != nil {
		return Event{}, fmt.Errorf("read event stream: %w", err)
	}
	if pending {
		event.Data = strings.Join(data, "\n")
		return event, nil
	}
	return Event{}, io.EOF
}
