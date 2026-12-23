package usagefeed

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

const (
	waitFor = 2 * time.Second
	tick    = 5 * time.Millisecond
)

var errStoreDown = errors.New("store down")

// fakeGroup hands out the batches sent on its channel, then blocks until
// the poll's context ends, as a quiet topic does.
type fakeGroup struct {
	batches chan []*kgo.Record

	mu        sync.Mutex
	committed []*kgo.Record
}

func newFakeGroup() *fakeGroup { return &fakeGroup{batches: make(chan []*kgo.Record, 4)} }

func (f *fakeGroup) PollFetches(ctx context.Context) kgo.Fetches {
	select {
	case records := <-f.batches:
		return kgo.Fetches{{Topics: []kgo.FetchTopic{{
			Topic: Topic, Partitions: []kgo.FetchPartition{{Partition: 0, Records: records}},
		}}}}
	case <-ctx.Done():
		return kgo.NewErrFetch(ctx.Err())
	}
}

func (f *fakeGroup) CommitRecords(_ context.Context, records ...*kgo.Record) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.committed = append(f.committed, records...)
	return nil
}

func (f *fakeGroup) commits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.committed)
}

// fakeStore keeps events by ID, failing while fails is above zero; with a
// gate, each call waits until the gate is closed.
type fakeStore struct {
	mu      sync.Mutex
	events  map[string]usage.Event
	calls   int
	fails   int
	entered chan context.Context
	gate    chan struct{}
}

func newFakeStore() *fakeStore { return &fakeStore{events: map[string]usage.Event{}} }

func (f *fakeStore) Record(ctx context.Context, event usage.Event) (bool, error) {
	if f.entered != nil {
		f.entered <- ctx
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fails > 0 {
		f.fails--
		return false, errStoreDown
	}
	_, seen := f.events[event.ID]
	f.events[event.ID] = event
	return !seen, nil
}

func (f *fakeStore) stored() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func eventRecord(t *testing.T, event usage.Event, offset int64) *kgo.Record {
	t.Helper()
	value, err := encode(event)
	require.NoError(t, err)
	return &kgo.Record{Topic: Topic, Value: value, Offset: offset}
}

// run starts consumer and returns a function that stops it and waits.
func run(t *testing.T, consumer *Consumer) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		consumer.Run(ctx)
		close(done)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(waitFor):
			t.Fatal("Run did not return after cancel")
		}
	}
}

func fastRetries() ConsumerOptions {
	return ConsumerOptions{BackoffBase: time.Millisecond, BackoffMax: time.Millisecond}
}

func TestConsumer_StoresEventAndCommits(t *testing.T) {
	t.Parallel()
	group, store := newFakeGroup(), newFakeStore()
	stop := run(t, NewConsumer(group, store, fastRetries(), slog.New(slog.DiscardHandler)))
	defer stop()

	group.batches <- []*kgo.Record{eventRecord(t, testEvent(), 0)}
	require.Eventually(t, func() bool { return group.commits() == 1 }, waitFor, tick)
	store.mu.Lock()
	defer store.mu.Unlock()
	stored := store.events[testEvent().ID]
	assert.Equal(t, testEvent(), stored, "every field survives the round trip")
}

func TestConsumer_RedeliveryDoesNotDuplicate(t *testing.T) {
	t.Parallel()
	group, store := newFakeGroup(), newFakeStore()
	stop := run(t, NewConsumer(group, store, fastRetries(), slog.New(slog.DiscardHandler)))
	defer stop()

	group.batches <- []*kgo.Record{eventRecord(t, testEvent(), 0)}
	group.batches <- []*kgo.Record{eventRecord(t, testEvent(), 0)} // redelivered after a rebalance
	require.Eventually(t, func() bool { return group.commits() == 2 }, waitFor, tick)
	assert.Equal(t, 1, store.stored())
}

// invalidCount counts what the consumer reports as invalid.
type invalidCount struct{ n atomic.Int32 }

func (i *invalidCount) InvalidEvent(context.Context) { i.n.Add(1) }

func TestConsumer_PoisonMessageSkipped(t *testing.T) {
	t.Parallel()
	group, store := newFakeGroup(), newFakeStore()
	var logs syncBuffer
	invalid := &invalidCount{}
	opts := fastRetries()
	opts.Observer = invalid
	stop := run(t, NewConsumer(group, store, opts, slog.New(slog.NewJSONHandler(&logs, nil))))
	defer stop()

	newer := eventRecord(t, testEvent(), 1)
	newer.Value = bytes.Replace(newer.Value, []byte(`"schema_version":1`), []byte(`"schema_version":2`), 1)
	group.batches <- []*kgo.Record{
		{Topic: Topic, Value: []byte("not json"), Offset: 0},
		newer,
		{Topic: Topic, Value: []byte(`{"schema_version":1,"team_id":""}`), Offset: 2},
		eventRecord(t, testEvent(), 3),
	}
	require.Eventually(t, func() bool { return group.commits() == 4 }, waitFor, tick,
		"poison records are committed, so they never block the partition")
	assert.Equal(t, 1, store.stored(), "only the valid event is stored")
	assert.Equal(t, 3, bytes.Count(logs.Bytes(), []byte("invalid usage event skipped")))
	assert.Contains(t, logs.String(), "unknown schema_version 2")
	assert.Equal(t, int32(3), invalid.n.Load(), "the observer counts each one")
}

func TestConsumer_StoreErrorRetriesTheSameRecord(t *testing.T) {
	t.Parallel()
	group, store := newFakeGroup(), newFakeStore()
	store.fails = 2
	stop := run(t, NewConsumer(group, store, fastRetries(), slog.New(slog.DiscardHandler)))
	defer stop()

	group.batches <- []*kgo.Record{eventRecord(t, testEvent(), 0)}
	require.Eventually(t, func() bool { return group.commits() == 1 }, waitFor, tick)
	store.mu.Lock()
	defer store.mu.Unlock()
	assert.Equal(t, 3, store.calls, "two failures, then stored")
	assert.Len(t, store.events, 1)
}

func TestConsumer_StopsCleanlyOnCancel(t *testing.T) {
	t.Parallel()
	group, store := newFakeGroup(), newFakeStore()
	store.entered, store.gate = make(chan context.Context, 1), make(chan struct{})
	stop := run(t, NewConsumer(group, store, fastRetries(), slog.New(slog.DiscardHandler)))

	group.batches <- []*kgo.Record{eventRecord(t, testEvent(), 0)}
	recordCtx := <-store.entered // the event is being stored
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("Run returned with an event in hand")
	case <-time.After(10 * tick):
	}
	require.NoError(t, recordCtx.Err(), "the store call is not cancelled by shutdown")
	close(store.gate)
	<-stopped
	assert.Equal(t, 1, group.commits(), "the event in hand is stored and committed")
}

func TestConsumer_StoreDownAtShutdownCommitsNothing(t *testing.T) {
	t.Parallel()
	group, store := newFakeGroup(), newFakeStore()
	store.fails = 1 << 30
	stop := run(t, NewConsumer(group, store, fastRetries(), slog.New(slog.DiscardHandler)))

	group.batches <- []*kgo.Record{eventRecord(t, testEvent(), 0)}
	require.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.calls >= 2
	}, waitFor, tick)
	stop()
	assert.Zero(t, group.commits(), "an event not stored is read again after a restart")
}

func TestNewConsumer_Defaults(t *testing.T) {
	t.Parallel()
	consumer := NewConsumer(newFakeGroup(), newFakeStore(), ConsumerOptions{}, slog.New(slog.DiscardHandler))
	assert.Equal(t, defaultBackoffBase, consumer.opts.BackoffBase)
	assert.Equal(t, defaultBackoffMax, consumer.opts.BackoffMax)
	assert.NotNil(t, consumer.opts.Tracer, "traces nothing, without nil checks")
	assert.Empty(t, consumer.opts.Propagator.Fields(), "carries nothing, without nil checks")
	consumer = NewConsumer(newFakeGroup(), newFakeStore(), ConsumerOptions{BackoffBase: time.Minute}, nil)
	assert.Equal(t, time.Minute, consumer.opts.BackoffMax, "never below the minimum")
}

// syncBuffer is a bytes.Buffer safe for the consumer's goroutine to log to.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // a bytes.Buffer never fails
}

func (b *syncBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

func (b *syncBuffer) String() string { return string(b.Bytes()) }
