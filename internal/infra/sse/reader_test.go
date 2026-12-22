package sse

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readAll reads every event until the reader stops, and the error it stopped with.
func readAll(t *testing.T, input string) ([]Event, error) {
	t.Helper()
	reader := NewReader(strings.NewReader(input))
	var events []Event
	for {
		event, err := reader.Next()
		if err != nil {
			return events, err
		}
		events = append(events, event)
	}
}

func TestReader_MultiLineData(t *testing.T) {
	t.Parallel()
	events, err := readAll(t, "data: first line\ndata: second line\n\ndata: next\n\n")
	require.ErrorIs(t, err, io.EOF)
	assert.Equal(t, []Event{{Data: "first line\nsecond line"}, {Data: "next"}}, events)
}

func TestReader_EventNames(t *testing.T) {
	t.Parallel()
	events, err := readAll(t, "event: message_start\ndata: {\"a\":1}\n\nevent: ping\ndata: {}\n\n")
	require.ErrorIs(t, err, io.EOF)
	assert.Equal(t, []Event{{Name: "message_start", Data: `{"a":1}`}, {Name: "ping", Data: "{}"}}, events)
}

func TestReader_IgnoresComments(t *testing.T) {
	t.Parallel()
	events, err := readAll(t, ": keep-alive\n\ndata: x\n: another comment\n\n")
	require.ErrorIs(t, err, io.EOF)
	assert.Equal(t, []Event{{Data: "x"}}, events, "a block of only comments is not an event")
}

func TestReader_EOF(t *testing.T) {
	t.Parallel()
	events, err := readAll(t, "")
	require.ErrorIs(t, err, io.EOF)
	assert.Empty(t, events)
}

func TestReader_DispatchesTheLastEventWithoutATrailingBlankLine(t *testing.T) {
	t.Parallel()
	events, err := readAll(t, "data: one\n\ndata: two")
	require.ErrorIs(t, err, io.EOF)
	assert.Equal(t, []Event{{Data: "one"}, {Data: "two"}}, events)
}

func TestReader_HandlesCRLFAndFieldsWithoutSpace(t *testing.T) {
	t.Parallel()
	events, err := readAll(t, "data:no-space\r\nid: 7\r\nretry: 100\r\n\r\ndata:  two spaces\r\n\r\n")
	require.ErrorIs(t, err, io.EOF)
	assert.Equal(t, []Event{{Data: "no-space"}, {Data: " two spaces"}}, events, "only one leading space is removed")
}

func TestReader_LineTooLong(t *testing.T) {
	t.Parallel()
	_, err := readAll(t, "data: "+strings.Repeat("x", maxLineBytes+1)+"\n\n")
	require.Error(t, err)
	assert.NotErrorIs(t, err, io.EOF)
}

// failingReader returns its error after the given text.
type failingReader struct {
	text string
	err  error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.text == "" {
		return 0, f.err
	}
	n := copy(p, f.text)
	f.text = f.text[n:]
	return n, nil
}

func TestReader_PassesOnReadErrors(t *testing.T) {
	t.Parallel()
	errCut := errors.New("connection reset")
	reader := NewReader(&failingReader{text: "data: one\n\ndata: half", err: errCut})

	first, err := reader.Next()
	require.NoError(t, err)
	assert.Equal(t, "one", first.Data)
	_, err = reader.Next()
	require.ErrorIs(t, err, errCut, "a half-read event is dropped, not dispatched")
}
