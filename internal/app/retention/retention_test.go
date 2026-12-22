package retention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	testNow    = time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a fixed clock
	errStoreDn = errors.New("store down")
)

// fakePruner answers each Prune with the next of its results, recording
// the arguments; it signals every call on calls.
type fakePruner struct {
	mu      sync.Mutex
	results []pruneResult
	cutoffs []time.Time
	batches []int
	calls   chan struct{}
}

type pruneResult struct {
	deleted int64
	ran     bool
	err     error
}

func (f *fakePruner) Prune(_ context.Context, cutoff time.Time, batch int) (int64, bool, error) {
	f.mu.Lock()
	f.cutoffs = append(f.cutoffs, cutoff)
	f.batches = append(f.batches, batch)
	result := pruneResult{ran: true}
	if len(f.results) > 0 {
		result, f.results = f.results[0], f.results[1:]
	}
	f.mu.Unlock()
	if f.calls != nil {
		f.calls <- struct{}{}
	}
	return result.deleted, result.ran, result.err
}

// logLines decodes the JSON log lines in buf.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range bytes.Lines(buf.Bytes()) {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(line, &decoded))
		lines = append(lines, decoded)
	}
	return lines
}

func TestJob_DeletesEventsOlderThanKeep(t *testing.T) {
	t.Parallel()
	store := &fakePruner{results: []pruneResult{{deleted: 12, ran: true}}}
	var logs bytes.Buffer
	job := New(store, Options{Keep: 48 * time.Hour, BatchSize: 7, Now: func() time.Time { return testNow }},
		slog.New(slog.NewJSONHandler(&logs, nil)))

	job.RunOnce(t.Context())
	assert.Equal(t, []time.Time{testNow.Add(-48 * time.Hour)}, store.cutoffs)
	assert.Equal(t, []int{7}, store.batches)
	lines := logLines(t, &logs)
	require.Len(t, lines, 1)
	assert.Equal(t, "usage retention done", lines[0]["msg"])
	assert.InDelta(t, 12, lines[0]["deleted"], 0)
}

func TestJob_Defaults(t *testing.T) {
	t.Parallel()
	store := &fakePruner{}
	job := New(store, Options{}, slog.New(slog.DiscardHandler))
	before := time.Now()
	job.RunOnce(t.Context())
	require.Len(t, store.cutoffs, 1)
	assert.WithinRange(t, store.cutoffs[0], before.Add(-DefaultKeep), time.Now().Add(-DefaultKeep),
		"90 days by default")
	assert.Equal(t, []int{DefaultBatchSize}, store.batches)
	assert.Equal(t, DefaultEvery, job.opts.Every)
}

func TestJob_LogsSkipsAndFailures(t *testing.T) {
	t.Parallel()
	store := &fakePruner{results: []pruneResult{{ran: false}, {deleted: 3, ran: true, err: errStoreDn}}}
	var logs bytes.Buffer
	job := New(store, Options{Now: func() time.Time { return testNow }},
		slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	job.RunOnce(t.Context())
	job.RunOnce(t.Context())
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	store.results = []pruneResult{{ran: true, err: context.Canceled}}
	job.RunOnce(cancelled)

	lines := logLines(t, &logs)
	require.Len(t, lines, 3)
	assert.Equal(t, []any{"DEBUG", "usage retention skipped: another replica is running it"},
		[]any{lines[0]["level"], lines[0]["msg"]})
	assert.Equal(t, []any{"ERROR", "usage retention failed", "store down"},
		[]any{lines[1]["level"], lines[1]["msg"], lines[1]["error"]})
	assert.Equal(t, []any{"INFO", "usage retention stopped by shutdown"}, []any{lines[2]["level"], lines[2]["msg"]})
}

func TestJob_RunsAtStartThenOnSchedule(t *testing.T) {
	t.Parallel()
	store := &fakePruner{calls: make(chan struct{})}
	job := New(store, Options{Every: time.Millisecond}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		job.Run(ctx)
		close(done)
	}()
	for range 3 { // at start, then twice on the ticker
		select {
		case <-store.calls:
		case <-time.After(time.Second):
			t.Fatal("the job did not run")
		}
	}
	cancel()
	go func() {
		for range store.calls {
			// drain a run racing the cancel, so Run can return
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
	close(store.calls) // Run has returned: nothing sends any more
}
