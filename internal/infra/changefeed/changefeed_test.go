package changefeed

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

const waitFor = 2 * time.Second

// fakeFetcher hands out the fetches sent on next, one per poll.
type fakeFetcher struct{ next chan kgo.Fetches }

func (f fakeFetcher) PollFetches(ctx context.Context) kgo.Fetches {
	select {
	case fetches := <-f.next:
		return fetches
	case <-ctx.Done():
		return kgo.NewErrFetch(ctx.Err())
	}
}

func records(n int) kgo.Fetches {
	partition := kgo.FetchPartition{}
	for range n {
		partition.Records = append(partition.Records, &kgo.Record{Topic: "switchyard.tenancy.v1"})
	}
	topic := kgo.FetchTopic{Topic: "switchyard.tenancy.v1", Partitions: []kgo.FetchPartition{partition}}
	return kgo.Fetches{{Topics: []kgo.FetchTopic{topic}}}
}

// startWatch runs Watch until the test ends.
func startWatch(t *testing.T, changes chan struct{}) fakeFetcher {
	t.Helper()
	fetcher := fakeFetcher{next: make(chan kgo.Fetches)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); Watch(ctx, fetcher, changes, slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() { cancel(); <-done })
	return fetcher
}

func TestWatch_SignalsOncePerBatch(t *testing.T) {
	t.Parallel()
	changes := make(chan struct{}, 1)
	fetcher := startWatch(t, changes)

	fetcher.next <- records(3)
	select {
	case <-changes:
	case <-time.After(waitFor):
		t.Fatal("no change signal")
	}
	fetcher.next <- records(0) // an empty poll signals nothing
	fetcher.next <- kgo.NewErrFetch(errors.New("broker gone"))
	fetcher.next <- records(0) // proves the previous polls were handled
	assert.Empty(t, changes)
}

func TestWatch_NeverBlocksOnAPendingSignal(t *testing.T) {
	t.Parallel()
	changes := make(chan struct{}, 1)
	fetcher := startWatch(t, changes)
	for range 3 {
		fetcher.next <- records(1) // the second and third find the signal pending
	}
	require.Len(t, changes, 1)
}

func TestWatch_StopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Watch(ctx, fakeFetcher{next: make(chan kgo.Fetches)}, make(chan struct{}, 1), slog.New(slog.DiscardHandler))
	}()
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatal("Watch did not return")
	}
}
