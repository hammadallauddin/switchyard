package usagefeed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

var errFlush = errors.New("broker gone")

// fakeProducer records what it is given and answers each with err.
type fakeProducer struct {
	mu       sync.Mutex
	records  []*kgo.Record
	err      error
	flushErr error
	ctxDone  bool
}

func (f *fakeProducer) TryProduce(ctx context.Context, record *kgo.Record, promise func(*kgo.Record, error)) {
	f.mu.Lock()
	f.records = append(f.records, record)
	f.ctxDone = ctx.Err() != nil
	f.mu.Unlock()
	promise(record, f.err)
}

func (f *fakeProducer) Flush(context.Context) error { return f.flushErr }

func testEvent() usage.Event {
	return usage.Event{
		ID:        "0193f2a1-7c3e-7000-8000-0000000000e1",
		RequestID: "req-1", TeamID: "0193f2a1-7c3e-7000-8000-000000000001", KeyID: "0193f2a1-7c3e-7000-8000-000000000002",
		Provider: "gemini-primary", Model: "gemini-3.6-flash", PromptTokens: 12, CompletionTokens: 7, ReasoningTokens: 2,
		Cost: 4, Status: 200, Latency: 1500 * time.Millisecond, FallbackCount: 1, Streamed: true,
		OccurredAt: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
	}
}

func TestPublisher_PublishesKeyedByTeamWithTheRequestID(t *testing.T) {
	t.Parallel()
	producer := &fakeProducer{}
	publisher := New(producer, nil, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // the request is over; the event still goes
	publisher.Publish(ctx, testEvent())

	require.Len(t, producer.records, 1)
	record := producer.records[0]
	assert.False(t, producer.ctxDone, "the event outlives the request")
	assert.Equal(t, Topic, record.Topic)
	assert.Equal(t, testEvent().TeamID, string(record.Key))
	assert.Equal(t, []kgo.RecordHeader{{Key: "request_id", Value: []byte("req-1")}}, record.Headers)
	assert.Equal(t, testEvent().OccurredAt, record.Timestamp)
	var body map[string]any
	require.NoError(t, json.Unmarshal(record.Value, &body))
	assert.InDelta(t, 1500, body["latency_ms"], 0)
	assert.InDelta(t, 4, body["cost_micros"], 0)
	assert.Zero(t, publisher.Dropped())
}

func TestPublisher_DropsWhenTheBufferIsFull(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	publisher := New(&fakeProducer{err: kgo.ErrMaxBuffered}, nil, slog.New(slog.NewJSONHandler(&logs, nil)))
	publisher.Publish(t.Context(), testEvent())
	assert.Equal(t, int64(1), publisher.Dropped())
	assert.Contains(t, logs.String(), `"level":"ERROR"`)
	assert.Contains(t, logs.String(), "usage event dropped")
}

func TestPublisher_DropsAnInvalidEvent(t *testing.T) {
	t.Parallel()
	producer := &fakeProducer{}
	publisher := New(producer, nil, slog.New(slog.DiscardHandler))
	bad := testEvent()
	bad.TeamID = ""
	publisher.Publish(t.Context(), bad)
	assert.Empty(t, producer.records)
	assert.Equal(t, int64(1), publisher.Dropped())
}

func TestPublisher_Flush(t *testing.T) {
	t.Parallel()
	require.NoError(t, New(&fakeProducer{}, nil, slog.New(slog.DiscardHandler)).Flush(t.Context()))
	broken := New(&fakeProducer{flushErr: errFlush}, nil, slog.New(slog.DiscardHandler))
	require.ErrorIs(t, broken.Flush(t.Context()), errFlush)
}

func TestEncode_MatchesTheSchema(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "resources", "schemas", "usage-event.v1.json"))
	require.NoError(t, err)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	require.NoError(t, compiler.AddResource("usage-event.v1.json", document))
	schema, err := compiler.Compile("usage-event.v1.json")
	require.NoError(t, err)

	failed := testEvent()
	failed.Provider, failed.Model, failed.Status = "", "", 502 // every attempt failed
	for _, event := range []usage.Event{testEvent(), failed} {
		body, err := encode(event)
		require.NoError(t, err)
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
		require.NoError(t, err)
		assert.NoError(t, schema.Validate(value))
	}
}
