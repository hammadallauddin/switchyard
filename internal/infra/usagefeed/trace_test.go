package usagefeed

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestUsageFeed_TheLedgerJoinsTheRequestsTrace(t *testing.T) {
	t.Parallel()
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
	producer := &fakeProducer{}
	ctx, request := tracer.Start(t.Context(), "POST /v1/chat/completions")
	New(producer, propagation.TraceContext{}, slog.New(slog.DiscardHandler)).Publish(ctx, testEvent())
	request.End()
	require.Len(t, producer.records, 1)
	record := producer.records[0]
	record.Partition, record.Offset = 2, 41

	group, store := newFakeGroup(), newFakeStore()
	opts := fastRetries()
	opts.Tracer, opts.Propagator = tracer, propagation.TraceContext{}
	stop := run(t, NewConsumer(group, store, opts, slog.New(slog.DiscardHandler)))
	group.batches <- []*kgo.Record{record, {Topic: Topic, Value: []byte("not json"), Offset: 42}}
	require.Eventually(t, func() bool { return group.commits() == 2 }, waitFor, tick)
	stop()

	ended := spans.Ended()
	require.Len(t, ended, 3, "the request, then one span per record")
	stored, invalid := ended[1], ended[2]
	assert.Equal(t, "process "+Topic, stored.Name())
	assert.Equal(t, trace.SpanKindConsumer, stored.SpanKind())
	assert.Equal(t, request.SpanContext().TraceID(), stored.SpanContext().TraceID(), "one trace, across Kafka")
	assert.Equal(t, request.SpanContext().SpanID(), stored.Parent().SpanID())
	assert.Contains(t, stored.Attributes(), attribute.String("messaging.system.name", "kafka"))
	assert.Contains(t, stored.Attributes(), attribute.String("messaging.destination.partition.id", "2"))
	assert.Contains(t, stored.Attributes(), attribute.Int64("messaging.kafka.offset", 41))
	assert.False(t, invalid.Parent().IsValid(), "a record without trace context starts its own trace")
	assert.Equal(t, codes.Error, invalid.Status().Code)
}

func TestHeaders_SetReplacesAndKeysLists(t *testing.T) {
	t.Parallel()
	record := &kgo.Record{Headers: []kgo.RecordHeader{{Key: "request_id", Value: []byte("req-1")}}}
	carrier := headers{record}
	carrier.Set("traceparent", "a")
	carrier.Set("traceparent", "b")
	assert.Equal(t, "b", carrier.Get("traceparent"))
	assert.Empty(t, carrier.Get("missing"))
	assert.Equal(t, []string{"request_id", "traceparent"}, carrier.Keys())
}
