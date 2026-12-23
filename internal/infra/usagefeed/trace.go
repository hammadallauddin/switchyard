package usagefeed

import (
	"strconv"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// attrOffset is the record's offset in its partition (messaging.kafka.offset
// is not yet in the stable conventions).
const attrOffset = attribute.Key("messaging.kafka.offset")

// headers carries trace context in a record's headers, so the ledger's
// work joins the trace of the request that made the event.
type headers struct{ record *kgo.Record }

var _ propagation.TextMapCarrier = headers{}

// Get returns the value of the header key, or "".
func (h headers) Get(key string) string {
	for _, header := range h.record.Headers {
		if header.Key == key {
			return string(header.Value)
		}
	}
	return ""
}

// Set sets the header key, replacing any value it had.
func (h headers) Set(key, value string) {
	for i, header := range h.record.Headers {
		if header.Key == key {
			h.record.Headers[i].Value = []byte(value)
			return
		}
	}
	h.record.Headers = append(h.record.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
}

// Keys lists the record's header keys.
func (h headers) Keys() []string {
	keys := make([]string, 0, len(h.record.Headers))
	for _, header := range h.record.Headers {
		keys = append(keys, header.Key)
	}
	return keys
}

// processAttributes describe the processing of record.
func processAttributes(record *kgo.Record) trace.SpanStartOption {
	return trace.WithAttributes(
		semconv.MessagingSystemNameKafka, semconv.MessagingOperationTypeProcess,
		semconv.MessagingDestinationName(record.Topic),
		semconv.MessagingDestinationPartitionID(strconv.Itoa(int(record.Partition))),
		attrOffset.Int64(record.Offset),
	)
}

// orNoTracer is tracer, or one that traces nothing.
func orNoTracer(tracer trace.Tracer) trace.Tracer {
	if tracer == nil {
		return noop.NewTracerProvider().Tracer("")
	}
	return tracer
}

// orNoPropagator is propagator, or one that carries nothing.
func orNoPropagator(propagator propagation.TextMapPropagator) propagation.TextMapPropagator {
	if propagator == nil {
		return propagation.NewCompositeTextMapPropagator()
	}
	return propagator
}
