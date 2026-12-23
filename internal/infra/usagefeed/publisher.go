// Package usagefeed publishes a usage event for every gateway call to
// Kafka, for the ledger to total. Publishing never holds a request: events
// wait in the Kafka client's buffer, which retries until the broker takes
// them, and are dropped (and counted) only when that buffer is full.
package usagefeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"

	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

// Topic is where usage events go.
const Topic = "switchyard.usage.v1"

// producer is the part of a Kafka client the publisher uses; *kgo.Client is one.
type producer interface {
	TryProduce(ctx context.Context, record *kgo.Record, promise func(*kgo.Record, error))
	Flush(ctx context.Context) error
}

// Publisher sends usage events to Topic.
type Publisher struct {
	client     producer
	propagator propagation.TextMapPropagator
	log        *slog.Logger
	dropped    atomic.Int64
}

// New returns a publisher on client. Give the client a bounded buffer
// (kgo.MaxBufferedRecords) to bound the memory events may wait in.
// propagator writes the request's trace context into each record's
// headers; nil writes none.
func New(client producer, propagator propagation.TextMapPropagator, log *slog.Logger) *Publisher {
	return &Publisher{client: client, propagator: orNoPropagator(propagator), log: log}
}

// Publish queues e and returns at once. An invalid event, or one that
// finds the buffer full, is dropped and counted.
func (p *Publisher) Publish(ctx context.Context, event usage.Event) {
	value, err := encode(event)
	if err != nil {
		p.drop(ctx, event, err)
		return
	}
	record := &kgo.Record{
		Topic:     Topic,
		Key:       []byte(event.TeamID),
		Value:     value,
		Timestamp: event.OccurredAt,
		Headers:   []kgo.RecordHeader{{Key: "request_id", Value: []byte(event.RequestID)}},
	}
	p.propagator.Inject(ctx, headers{record})
	// The request's context ends with the request; the event must outlive it.
	p.client.TryProduce(context.WithoutCancel(ctx), record, func(_ *kgo.Record, err error) {
		if err != nil {
			p.drop(ctx, event, err)
		}
	})
}

// Dropped is how many events were lost since start.
func (p *Publisher) Dropped() int64 { return p.dropped.Load() }

// Flush waits until every queued event is sent or ctx ends; call it on
// shutdown, after the last request.
func (p *Publisher) Flush(ctx context.Context) error {
	if err := p.client.Flush(ctx); err != nil {
		return fmt.Errorf("flush usage events: %w", err)
	}
	return nil
}

func (p *Publisher) drop(ctx context.Context, event usage.Event, err error) {
	p.dropped.Add(1)
	level := slog.LevelWarn
	if errors.Is(err, kgo.ErrMaxBuffered) {
		level = slog.LevelError // the broker is not keeping up: usage is being lost
	}
	p.log.Log(ctx, level, "usage event dropped", slog.String("request_id", event.RequestID), slog.Any("error", err))
}

// wireEvent is a usage event on the wire; see resources/schemas/usage-event.v1.json.
type wireEvent struct {
	SchemaVersion    int       `json:"schema_version"`
	EventID          string    `json:"event_id"`
	RequestID        string    `json:"request_id"`
	TeamID           string    `json:"team_id"`
	KeyID            string    `json:"key_id"`
	Provider         string    `json:"provider,omitempty"`
	Model            string    `json:"model,omitempty"`
	PromptTokens     int       `json:"prompt_tokens"`
	CompletionTokens int       `json:"completion_tokens"`
	ReasoningTokens  int       `json:"reasoning_tokens"`
	CostMicros       int64     `json:"cost_micros"`
	UsageEstimated   bool      `json:"usage_estimated"`
	Status           int       `json:"status"`
	LatencyMS        int64     `json:"latency_ms"`
	FallbackCount    int       `json:"fallback_count"`
	Streamed         bool      `json:"streamed"`
	OccurredAt       time.Time `json:"occurred_at"`
}

func encode(event usage.Event) ([]byte, error) {
	if err := event.Validate(); err != nil {
		return nil, fmt.Errorf("invalid usage event: %w", err)
	}
	return json.Marshal(wireEvent{
		SchemaVersion: usage.SchemaVersion, EventID: event.ID,
		RequestID: event.RequestID, TeamID: event.TeamID, KeyID: event.KeyID,
		Provider: event.Provider, Model: event.Model,
		PromptTokens: event.PromptTokens, CompletionTokens: event.CompletionTokens,
		ReasoningTokens: event.ReasoningTokens, CostMicros: int64(event.Cost), UsageEstimated: event.UsageEstimated,
		Status: event.Status, LatencyMS: event.Latency.Milliseconds(), FallbackCount: event.FallbackCount,
		Streamed: event.Streamed, OccurredAt: event.OccurredAt.UTC(),
	})
}
