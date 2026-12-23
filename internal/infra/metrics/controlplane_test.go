package metrics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/domain/usage"
	"github.com/hammadallauddin/switchyard/internal/infra/usagefeed"
)

var (
	errDown                    = errors.New("down")
	_       usagefeed.Observer = (*ControlPlane)(nil)
)

func newControlPlane(t *testing.T) *ControlPlane {
	t.Helper()
	return NewControlPlane(prometheus.NewRegistry())
}

// fakeStore answers every Record and Prune the same way.
type fakeStore struct {
	inserted bool
	deleted  int64
	ran      bool
	err      error
}

func (f fakeStore) Record(context.Context, usage.Event) (bool, error) { return f.inserted, f.err }

func (f fakeStore) Prune(context.Context, time.Time, int) (int64, bool, error) {
	return f.deleted, f.ran, f.err
}

func (f fakeStore) RecordAuthFailure(context.Context, string, time.Time) error { return f.err }

func (f fakeStore) ProduceSync(context.Context, ...*kgo.Record) kgo.ProduceResults {
	return kgo.ProduceResults{{Err: f.err}}
}

func TestLedgerMetrics_CountsDuplicates(t *testing.T) {
	t.Parallel()
	metrics := newControlPlane(t)
	for _, store := range []fakeStore{{inserted: true}, {inserted: false}, {err: errDown}} {
		_, _ = metrics.LedgerStore(store).Record(t.Context(), usage.Event{})
	}
	metrics.InvalidEvent(t.Context())

	assert.InDelta(t, 1, testutil.ToFloat64(metrics.ledgerEvents.WithLabelValues(resultInserted)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.ledgerEvents.WithLabelValues(resultDuplicate)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.ledgerEvents.WithLabelValues(resultInvalid)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.ledgerErrors), 0, "an error is neither inserted nor duplicate")
}

func TestLedgerMetrics_CountsRetention(t *testing.T) {
	t.Parallel()
	metrics := newControlPlane(t)
	for _, store := range []fakeStore{{deleted: 7, ran: true}, {ran: false}, {deleted: 2, ran: true, err: errDown}} {
		_, _, _ = metrics.Pruner(store).Prune(t.Context(), time.Now(), 100)
	}
	assert.InDelta(t, 9, testutil.ToFloat64(metrics.retentionDel), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.retentionRuns.WithLabelValues(runDone)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.retentionRuns.WithLabelValues(runSkipped)), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.retentionRuns.WithLabelValues(runFailed)), 0)
}

func TestTenancyMetrics_AuthFailuresCounted(t *testing.T) {
	t.Parallel()
	metrics := newControlPlane(t)
	require.NoError(t, metrics.Auditor(fakeStore{}).RecordAuthFailure(t.Context(), "10.0.0.1", time.Now()))
	require.ErrorIs(t, metrics.Auditor(fakeStore{err: errDown}).RecordAuthFailure(t.Context(), "10.0.0.1", time.Now()),
		errDown, "the audit log's error still reaches the caller")
	assert.InDelta(t, 2, testutil.ToFloat64(metrics.authFailures), 0, "counted even when the audit log is down")
}

func TestTenancyMetrics_OutboxPublishes(t *testing.T) {
	t.Parallel()
	metrics := newControlPlane(t)
	records := []*kgo.Record{{}, {}, {}}
	require.NoError(t, metrics.Producer(fakeStore{}).ProduceSync(t.Context(), records...).FirstErr())
	require.Error(t, metrics.Producer(fakeStore{err: errDown}).ProduceSync(t.Context(), records...).FirstErr())
	assert.InDelta(t, 3, testutil.ToFloat64(metrics.outboxPublished), 0)
	assert.InDelta(t, 1, testutil.ToFloat64(metrics.outboxFailures), 0)
}
