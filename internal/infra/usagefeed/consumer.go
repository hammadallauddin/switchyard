package usagefeed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

// Group is the consumer group the ledger reads Topic in: the replicas share
// its partitions, and its committed offsets survive restarts.
const Group = "switchyard-ledger"

const (
	// recordTimeout bounds one attempt to store an event. Attempts run on a
	// context of their own, so one under way when shutdown starts finishes.
	recordTimeout = 10 * time.Second
	// commitTimeout bounds committing offsets, also on shutdown.
	commitTimeout = 5 * time.Second
	// defaultBackoffBase and defaultBackoffMax bound the pause between
	// attempts to store an event while the store fails.
	defaultBackoffBase = 100 * time.Millisecond
	defaultBackoffMax  = 5 * time.Second
)

// errUnknownSchema: a record of a schema version this consumer cannot read.
var errUnknownSchema = errors.New("unknown schema_version")

// groupConsumer is the part of a Kafka group consumer Consumer uses;
// *kgo.Client is one.
type groupConsumer interface {
	PollFetches(ctx context.Context) kgo.Fetches
	CommitRecords(ctx context.Context, records ...*kgo.Record) error
}

// recorder stores events; postgres.Ledger is one. inserted is false for an
// event already stored.
type recorder interface {
	Record(ctx context.Context, event usage.Event) (inserted bool, err error)
}

// ConsumerOptions tunes a Consumer; zero values use the defaults.
type ConsumerOptions struct {
	BackoffBase time.Duration // the first pause between attempts to store an event
	BackoffMax  time.Duration // the longest pause
	Observer    Observer      // told of invalid events (metrics); nil tells no one
	// Tracer traces the processing of each record, as part of the trace
	// Propagator finds in its headers; nil traces nothing.
	Tracer     trace.Tracer
	Propagator propagation.TextMapPropagator
}

// Observer is told of the events the consumer skips as invalid; stored
// events are measured at the store.
type Observer interface {
	InvalidEvent(ctx context.Context)
}

// Consumer reads usage events from Topic into the ledger. Delivery is at
// least once: offsets are committed only after their events are stored,
// a rebalance may hand uncommitted records to another replica, and the
// store ignores events it already has.
type Consumer struct {
	client groupConsumer
	store  recorder
	opts   ConsumerOptions
	log    *slog.Logger
}

// NewConsumer returns a consumer that stores what client reads in store.
func NewConsumer(client groupConsumer, store recorder, opts ConsumerOptions, log *slog.Logger) *Consumer {
	if opts.BackoffBase <= 0 {
		opts.BackoffBase = defaultBackoffBase
	}
	if opts.BackoffMax < opts.BackoffBase {
		opts.BackoffMax = max(defaultBackoffMax, opts.BackoffBase)
	}
	opts.Tracer, opts.Propagator = orNoTracer(opts.Tracer), orNoPropagator(opts.Propagator)
	return &Consumer{client: client, store: store, opts: opts, log: log}
}

// Run stores events until ctx ends. A record that is not a valid event is
// logged and skipped; while the store fails, the same record is retried,
// with a growing pause. When ctx ends, the record in hand is finished and
// the offsets of stored records are committed.
func (c *Consumer) Run(ctx context.Context) {
	for ctx.Err() == nil {
		fetches := c.client.PollFetches(ctx)
		fetches.EachError(func(topic string, partition int32, err error) {
			if !errors.Is(err, context.Canceled) {
				c.log.WarnContext(ctx, "usage feed fetch failed",
					slog.String("topic", topic), slog.Int("partition", int(partition)), slog.Any("error", err))
			}
		})
		var done []*kgo.Record
		for _, record := range fetches.Records() {
			if !c.handle(ctx, record) {
				break // ctx ended while the store failed: it is read again after a restart
			}
			done = append(done, record)
		}
		c.commit(ctx, done)
	}
}

// handle stores record's event and reports whether the record is done
// (stored, or skipped as invalid).
func (c *Consumer) handle(ctx context.Context, record *kgo.Record) bool {
	ctx = c.opts.Propagator.Extract(ctx, headers{record})
	ctx, span := c.opts.Tracer.Start(ctx, "process "+record.Topic, trace.WithSpanKind(trace.SpanKindConsumer),
		processAttributes(record))
	defer span.End()
	event, err := decode(record.Value)
	if err != nil {
		span.SetStatus(codes.Error, "invalid usage event")
		c.log.ErrorContext(ctx, "invalid usage event skipped", slog.Int("partition", int(record.Partition)),
			slog.Int64("offset", record.Offset), slog.Any("error", err))
		if c.opts.Observer != nil {
			c.opts.Observer.InvalidEvent(ctx)
		}
		return true
	}
	pause := c.opts.BackoffBase
	for {
		if err := c.attempt(ctx, event); err == nil {
			return true
		} else if ctx.Err() == nil {
			span.AddEvent("store failed; retrying")
			c.log.WarnContext(ctx, "usage event not stored; retrying", slog.String("event_id", event.ID),
				slog.Duration("retry_in", pause), slog.Any("error", err))
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		pause = min(pause+pause, c.opts.BackoffMax) // doubles each time
	}
}

// attempt makes one attempt to store event, on a context that outlives ctx.
func (c *Consumer) attempt(ctx context.Context, event usage.Event) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if _, err := c.store.Record(recordCtx, event); err != nil {
		return fmt.Errorf("store usage event %s: %w", event.ID, err)
	}
	return nil
}

// commit commits the offsets of records, even when ctx has ended.
func (c *Consumer) commit(ctx context.Context, records []*kgo.Record) {
	if len(records) == 0 {
		return
	}
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if err := c.client.CommitRecords(commitCtx, records...); err != nil {
		// The records are read again; the store ignores the ones it has.
		c.log.WarnContext(ctx, "usage feed offsets not committed", slog.Any("error", err))
	}
}

// decode reads a record's value as a valid usage event.
func decode(value []byte) (usage.Event, error) {
	var wire wireEvent
	if err := json.Unmarshal(value, &wire); err != nil {
		return usage.Event{}, fmt.Errorf("decode usage event: %w", err)
	}
	if wire.SchemaVersion != usage.SchemaVersion {
		return usage.Event{}, fmt.Errorf("%w %d", errUnknownSchema, wire.SchemaVersion)
	}
	event := usage.Event{
		ID: wire.EventID, RequestID: wire.RequestID, TeamID: wire.TeamID, KeyID: wire.KeyID,
		Provider: wire.Provider, Model: wire.Model,
		PromptTokens: wire.PromptTokens, CompletionTokens: wire.CompletionTokens,
		ReasoningTokens: wire.ReasoningTokens, Cost: budget.Micros(wire.CostMicros),
		UsageEstimated: wire.UsageEstimated, Status: wire.Status,
		Latency: time.Duration(wire.LatencyMS) * time.Millisecond, FallbackCount: wire.FallbackCount,
		Streamed: wire.Streamed, OccurredAt: wire.OccurredAt,
	}
	if err := event.Validate(); err != nil {
		return usage.Event{}, fmt.Errorf("invalid usage event: %w", err)
	}
	return event, nil
}
