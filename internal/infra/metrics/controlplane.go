package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

// Ledger event results.
const (
	resultInserted  = "inserted"
	resultDuplicate = "duplicate"
	resultInvalid   = "invalid"
)

// Retention run results.
const (
	runDone    = "done"
	runSkipped = "skipped"
	runFailed  = "failed"
)

// storeBuckets cover a fast insert (a millisecond) to a slow database.
func storeBuckets() []float64 {
	return []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}
}

// ControlPlane holds the control plane's and the ledger's metrics. It
// wraps the ports those components already use (auditor, producer, store,
// pruner), so they need no changes to be measured.
type ControlPlane struct {
	authFailures    prometheus.Counter
	outboxPublished prometheus.Counter
	outboxFailures  prometheus.Counter
	ledgerEvents    *prometheus.CounterVec // result
	ledgerErrors    prometheus.Counter
	ledgerStore     prometheus.Observer
	retentionDel    prometheus.Counter
	retentionRuns   *prometheus.CounterVec // result
}

// NewControlPlane registers the control plane's and ledger's metrics.
func NewControlPlane(registry prometheus.Registerer) *ControlPlane {
	factory := factory{registry}
	return &ControlPlane{
		authFailures: factory.counter("admin_auth_failures_total",
			"Admin API requests with a missing or wrong admin token.").WithLabelValues(),
		outboxPublished: factory.counter("outbox_events_published_total",
			"Domain events the outbox relay published to Kafka.").WithLabelValues(),
		outboxFailures: factory.counter("outbox_publish_failures_total",
			"Outbox batches Kafka did not take; the relay retries them.").WithLabelValues(),
		ledgerEvents: factory.counter("ledger_events_total",
			"Usage events read into the ledger, by result (inserted, duplicate, invalid).", "result"),
		ledgerErrors: factory.counter("ledger_store_errors_total",
			"Failed attempts to store a usage event; the consumer retries them.").WithLabelValues(),
		ledgerStore: factory.histogram("ledger_store_duration_seconds",
			"Time to store one usage event and its totals.", storeBuckets()).WithLabelValues(),
		retentionDel: factory.counter("ledger_retention_deleted_total",
			"Raw usage events deleted by the retention job.").WithLabelValues(),
		retentionRuns: factory.counter("ledger_retention_runs_total",
			"Retention runs, by result (done, skipped while another replica ran it, failed).", "result"),
	}
}

// InvalidEvent counts a usage event the ledger's consumer skipped as invalid.
func (c *ControlPlane) InvalidEvent(context.Context) {
	c.ledgerEvents.WithLabelValues(resultInvalid).Inc()
}

// auditor records failed admin logins; postgres.Repository is one.
type auditor interface {
	RecordAuthFailure(ctx context.Context, clientIP string, at time.Time) error
}

// Auditor counts failed admin logins on their way to the audit log.
type Auditor struct {
	next    auditor
	metrics *ControlPlane
}

// Auditor wraps next.
func (c *ControlPlane) Auditor(next auditor) *Auditor { return &Auditor{next: next, metrics: c} }

// RecordAuthFailure counts the failure, then records it.
func (a *Auditor) RecordAuthFailure(ctx context.Context, clientIP string, at time.Time) error {
	a.metrics.authFailures.Inc()
	return a.next.RecordAuthFailure(ctx, clientIP, at) //nolint:wrapcheck // the wrapped auditor's own error
}

// producer writes records and waits for the broker; *kgo.Client is one.
type producer interface {
	ProduceSync(ctx context.Context, records ...*kgo.Record) kgo.ProduceResults
}

// Producer counts what the outbox relay publishes.
type Producer struct {
	next    producer
	metrics *ControlPlane
}

// Producer wraps next.
func (c *ControlPlane) Producer(next producer) *Producer { return &Producer{next: next, metrics: c} }

// ProduceSync produces records and counts them, or the failed batch.
func (p *Producer) ProduceSync(ctx context.Context, records ...*kgo.Record) kgo.ProduceResults {
	results := p.next.ProduceSync(ctx, records...)
	if results.FirstErr() != nil {
		p.metrics.outboxFailures.Inc()
	} else {
		p.metrics.outboxPublished.Add(float64(len(records)))
	}
	return results
}

// recorder stores usage events; postgres.Ledger is one.
type recorder interface {
	Record(ctx context.Context, event usage.Event) (inserted bool, err error)
}

// LedgerStore times and counts what the ledger's consumer stores.
type LedgerStore struct {
	next    recorder
	metrics *ControlPlane
}

// LedgerStore wraps next.
func (c *ControlPlane) LedgerStore(next recorder) *LedgerStore {
	return &LedgerStore{next: next, metrics: c}
}

// Record stores event, counting it as inserted or duplicate, or the error.
func (l *LedgerStore) Record(ctx context.Context, event usage.Event) (bool, error) {
	start := time.Now()
	inserted, err := l.next.Record(ctx, event)
	observe(ctx, l.metrics.ledgerStore, time.Since(start))
	switch {
	case err != nil:
		l.metrics.ledgerErrors.Inc()
	case inserted:
		l.metrics.ledgerEvents.WithLabelValues(resultInserted).Inc()
	default:
		l.metrics.ledgerEvents.WithLabelValues(resultDuplicate).Inc()
	}
	return inserted, err //nolint:wrapcheck // the wrapped store's own error
}

// pruner deletes old raw usage events; postgres.Ledger is one.
type pruner interface {
	Prune(ctx context.Context, cutoff time.Time, batch int) (deleted int64, ran bool, err error)
}

// Pruner counts what the retention job deletes.
type Pruner struct {
	next    pruner
	metrics *ControlPlane
}

// Pruner wraps next.
func (c *ControlPlane) Pruner(next pruner) *Pruner { return &Pruner{next: next, metrics: c} }

// Prune deletes, counting the run's result and the events deleted.
func (p *Pruner) Prune(ctx context.Context, cutoff time.Time, batch int) (int64, bool, error) {
	deleted, ran, err := p.next.Prune(ctx, cutoff, batch)
	p.metrics.retentionDel.Add(float64(deleted))
	switch {
	case err != nil:
		p.metrics.retentionRuns.WithLabelValues(runFailed).Inc()
	case !ran:
		p.metrics.retentionRuns.WithLabelValues(runSkipped).Inc()
	default:
		p.metrics.retentionRuns.WithLabelValues(runDone).Inc()
	}
	return deleted, ran, err //nolint:wrapcheck // the wrapped store's own error
}
