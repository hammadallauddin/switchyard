//go:build e2e && load

package main_test

// The load and chaos test (tests/load/README.md): two replicas behind a
// load balancer that follows /ready, as the edge does, take a steady stream
// of chat calls (a fifth of them streamed) from one team while the primary
// provider fails for a while and one replica is restarted. It reports what
// the clients saw and the gateway's own overhead, and fails if a call that
// should have been answered was not, or if overhead misses its target.
//
// make test-load (LOAD_RATE=200 LOAD_DURATION=5m by default). It runs on the
// e2e harness (TestMain's containers), against replicas and fake providers
// of its own.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	main "github.com/hammadallauddin/switchyard/cmd/service"
)

var errNotStopped = errors.New("did not stop within 30s")

const (
	// providerLatency is how long the fake providers take to answer.
	providerLatency = `{"delay_ms":50}`
	// overheadTarget is the gateway overhead the p95 must stay under.
	overheadTarget = 10 * time.Millisecond
	// streamShare is the share of calls that stream (one in five).
	streamShare = 5
)

// loadSettings are the knobs, from the environment.
type loadSettings struct {
	rate     int           // calls per second
	duration time.Duration // how long the load runs
}

func loadSettingsFromEnv(t *testing.T) loadSettings {
	t.Helper()
	settings := loadSettings{rate: 200, duration: 5 * time.Minute}
	if text := os.Getenv("LOAD_RATE"); text != "" {
		rate, err := strconv.Atoi(text)
		require.NoError(t, err, "LOAD_RATE")
		settings.rate = rate
	}
	if text := os.Getenv("LOAD_DURATION"); text != "" {
		duration, err := time.ParseDuration(text)
		require.NoError(t, err, "LOAD_DURATION")
		settings.duration = duration
	}
	return settings
}

// loadReplica is one replica of the service the load test runs and can
// restart.
type loadReplica struct {
	url    string
	args   []string
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan error
}

// start runs the replica and waits until it is healthy.
func (r *loadReplica) start() error {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- main.Run(ctx, io.Discard, r.args, testEnv) }()
	r.mu.Lock()
	r.cancel, r.done = cancel, done
	r.mu.Unlock()
	return waitHealthy(r.url, done)
}

// stop shuts the replica down gracefully, as SIGTERM does.
func (r *loadReplica) stop() error {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	cancel()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		return fmt.Errorf("%s: %w", r.url, errNotStopped)
	}
}

// balancer sends each call to a ready replica in turn, and tries another
// once when a connection is refused, like the edge (proxy_next_upstream).
type balancer struct {
	replicas []*loadReplica
	ready    []atomic.Bool
	next     atomic.Uint64
}

// watch polls each replica's /ready until ctx ends.
func (b *balancer) watch(ctx context.Context, client *http.Client) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		for i, replica := range b.replicas {
			request, _ := http.NewRequestWithContext(ctx, http.MethodGet, replica.url+"/ready", nil)
			response, err := client.Do(request)
			b.ready[i].Store(err == nil && response.StatusCode == http.StatusOK)
			if err == nil {
				_ = response.Body.Close()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// pick returns the next ready replica's URL, skipping skip.
func (b *balancer) pick(skip string) string {
	for range len(b.replicas) {
		i := int(b.next.Add(1) % uint64(len(b.replicas))) //nolint:gosec // a small index
		if b.ready[i].Load() && b.replicas[i].url != skip {
			return b.replicas[i].url
		}
	}
	return ""
}

// outcome is what one call's client saw.
type outcome struct {
	at       time.Duration // since the load started
	latency  time.Duration
	status   int  // 0: no answer at all
	streamed bool // asked for a stream
	clean    bool // a stream that ended with [DONE] and no error event
	retried  bool // a refused connection sent it to the other replica
}

func (o outcome) ok() bool { return o.status == http.StatusOK && (!o.streamed || o.clean) }

// call sends one chat call through the balancer and records what came back.
func call(
	ctx context.Context, client *http.Client, lb *balancer, key string, streamed bool, started time.Time,
) outcome {
	body := chatRequest
	if streamed {
		body = streamRequest
	}
	result := outcome{at: time.Since(started), streamed: streamed}
	begin := time.Now()
	defer func() { result.latency = time.Since(begin) }()
	tried := ""
	for attempt := range 2 {
		target := lb.pick(tried)
		if target == "" {
			return result
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, target+"/v1/chat/completions",
			strings.NewReader(body))
		if err != nil {
			return result
		}
		request.Header.Set("Authorization", "Bearer "+key)
		response, err := client.Do(request)
		if err != nil {
			tried, result.retried = target, attempt == 0
			continue
		}
		result.status = response.StatusCode
		if streamed {
			result.clean = cleanStream(response.Body)
		} else {
			_, _ = io.Copy(io.Discard, response.Body)
		}
		_ = response.Body.Close()
		result.latency = time.Since(begin)
		return result
	}
	return result
}

// cleanStream reads an SSE body and reports whether it ended with [DONE]
// and carried no error event.
func cleanStream(body io.Reader) bool {
	scanner := bufio.NewScanner(body)
	last, failed := "", false
	for scanner.Scan() {
		if payload, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
			last = payload
			failed = failed || strings.Contains(payload, `"error"`)
		}
	}
	return scanner.Err() == nil && last == "[DONE]" && !failed
}

// histogram is a Prometheus histogram summed over replicas.
type histogram struct {
	bounds []float64
	counts []float64 // cumulative, per bound
	count  float64
}

// scrapeHistogram adds name's buckets from baseURL/metrics into h.
func scrapeHistogram(t *testing.T, client *http.Client, baseURL, name string, h *histogram) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/metrics", nil)
	require.NoError(t, err)
	response, err := client.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	index := 0
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, name+"_bucket{le=\""); ok {
			bound, value, _ := strings.Cut(rest, "\"} ")
			value, _, _ = strings.Cut(value, " # ")
			upper, _ := strconv.ParseFloat(bound, 64)
			n, _ := strconv.ParseFloat(value, 64)
			if len(h.bounds) <= index {
				h.bounds, h.counts = append(h.bounds, upper), append(h.counts, 0)
			}
			h.counts[index] += n
			index++
		}
		if rest, ok := strings.CutPrefix(line, name+"_count "); ok {
			n, _ := strconv.ParseFloat(rest, 64)
			h.count += n
		}
	}
	require.NoError(t, scanner.Err())
}

// quantile estimates q by linear interpolation within its bucket.
func (h *histogram) quantile(q float64) float64 {
	rank := q * h.count
	lower, below := 0.0, 0.0
	for i, upper := range h.bounds {
		if h.counts[i] >= rank {
			if math.IsInf(upper, 1) {
				return lower
			}
			return lower + (upper-lower)*(rank-below)/(h.counts[i]-below)
		}
		lower, below = upper, h.counts[i]
	}
	return lower
}

// under is the share of observations at or under bound.
func (h *histogram) under(bound float64) float64 {
	for i, upper := range h.bounds {
		if upper == bound {
			return h.counts[i] / h.count
		}
	}
	return math.NaN()
}

func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[min(len(sorted)-1, int(q*float64(len(sorted))))]
}

//nolint:paralleltest // it measures: nothing else may run beside it
func TestLoad_ChaosWindowWithoutClientErrors(t *testing.T) {
	settings := loadSettingsFromEnv(t)
	primary, secondary := startMock(t), startMock(t)
	addFault(t, primary, providerLatency)
	addFault(t, secondary, providerLatency)

	replicas := make([]*loadReplica, 2)
	for i := range replicas {
		port := freePort(t)
		config := strings.ReplaceAll(testProfile, "port: "+testProfilePort, "port: "+port)
		config = strings.Replace(config, "http://"+testProfileLLMAddr, primary, 1)
		config = strings.Replace(config, "http://"+testProfileLLMAddr, secondary, 1)
		config = strings.ReplaceAll(config, "shutdown_delay: 0s", "shutdown_delay: 1s")
		config = strings.ReplaceAll(config, "drain_timeout: 1s", "drain_timeout: 10s")
		config = strings.ReplaceAll(config, "max_conns: 5", "max_conns: 10")
		replicas[i] = &loadReplica{url: "http://127.0.0.1:" + port, args: []string{"-config", writeConfig(t, config)}}
		require.NoError(t, replicas[i].start())
	}
	t.Cleanup(func() {
		for _, replica := range replicas {
			_ = replica.stop()
		}
	})
	// support-assist: limits and budget well above what the load needs.
	teamID, key := newTeamKey(t, fmt.Sprintf(`"rps":%d,"burst":%d,"budget_micros":1000000000000`,
		settings.rate*2, settings.rate*4))
	for _, replica := range replicas {
		require.Eventually(t, func() bool {
			return doAs(t, key, http.MethodPost, replica.url+"/v1/chat/completions", "{}").code == http.StatusBadRequest
		}, waitFor, tick, "%s has the key", replica.url)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = settings.rate
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	lb := &balancer{replicas: replicas, ready: make([]atomic.Bool, len(replicas))}
	watchCtx, stopWatching := context.WithCancel(t.Context())
	defer stopWatching()
	go lb.watch(watchCtx, client)
	require.Eventually(t, func() bool { return lb.pick("") != "" }, waitFor, tick)

	// The chaos schedule, as shares of the run: the primary provider fails
	// from 20% to 40%; the second replica restarts at 60%.
	fifth := settings.duration / 5
	chaos := struct{ from, to time.Duration }{fifth, 2 * fifth}
	var chaosErr error
	var restartedAt, readyAgainAt time.Duration
	chaosDone := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(chaosDone)
		time.Sleep(chaos.from)
		if chaosErr = setFault(client, primary, `{"status":503}`); chaosErr != nil {
			return
		}
		time.Sleep(chaos.to - chaos.from)
		if chaosErr = setFault(client, primary, providerLatency); chaosErr != nil {
			return
		}
		time.Sleep(3*fifth - chaos.to)
		restartedAt = time.Since(started)
		if chaosErr = replicas[1].stop(); chaosErr == nil {
			chaosErr = replicas[1].start()
			readyAgainAt = time.Since(started)
		}
	}()

	var mu sync.Mutex
	outcomes := make([]outcome, 0, settings.rate*int(settings.duration.Seconds()))
	var wg sync.WaitGroup
	interval := time.Second / time.Duration(settings.rate)
	ticker := time.NewTicker(interval)
	sent := 0
	for time.Since(started) < settings.duration {
		<-ticker.C
		streamed := sent%streamShare == 0
		sent++
		wg.Go(func() {
			result := call(t.Context(), client, lb, key, streamed, started)
			mu.Lock()
			outcomes = append(outcomes, result)
			mu.Unlock()
		})
	}
	ticker.Stop()
	wg.Wait()
	elapsed := time.Since(started)
	<-chaosDone

	var overhead histogram
	for _, replica := range replicas {
		scrapeHistogram(t, client, replica.url, "switchyard_gateway_overhead_seconds", &overhead)
	}
	report(t, settings, elapsed, outcomes, chaos, restartedAt, readyAgainAt, &overhead)

	require.NoError(t, chaosErr, "the chaos schedule ran: a provider outage and a clean replica restart")
	failed := slices.DeleteFunc(slices.Clone(outcomes), outcome.ok)
	assert.Empty(t, failed, "every call is answered, chaos window included (first: %v)", first(failed))
	assert.Less(t, overhead.quantile(0.95), overheadTarget.Seconds(), "gateway overhead p95")

	pool := openDatabase(t)
	assert.Eventually(t, func() bool {
		return ledgerOf(t, pool, teamID).events == len(outcomes)
	}, time.Minute, time.Second, "every answered call reaches the ledger")
}

// setFault replaces the fake provider's faults with fault.
func setFault(client *http.Client, mockURL, fault string) error {
	for _, step := range []struct{ method, body string }{{http.MethodDelete, ""}, {http.MethodPost, fault}} {
		request, err := http.NewRequestWithContext(context.Background(), step.method, mockURL+"/_mock/faults",
			strings.NewReader(step.body))
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		_ = response.Body.Close()
		if response.StatusCode >= http.StatusMultipleChoices {
			return fmt.Errorf("%s %s/_mock/faults: %w %d", step.method, mockURL, errUnexpectedStatus, response.StatusCode)
		}
	}
	return nil
}

func first(outcomes []outcome) any {
	if len(outcomes) == 0 {
		return nil
	}
	return outcomes[0]
}

// report prints the results as the Markdown table tests/load/README.md
// keeps.
func report(t *testing.T, settings loadSettings, elapsed time.Duration, outcomes []outcome,
	chaos struct{ from, to time.Duration }, restartedAt, readyAgainAt time.Duration, overhead *histogram,
) {
	t.Helper()
	latencies := make([]time.Duration, 0, len(outcomes))
	var ok, streams, inChaos, chaosOK, retried int
	for _, o := range outcomes {
		latencies = append(latencies, o.latency)
		if o.ok() {
			ok++
		}
		if o.streamed {
			streams++
		}
		if o.retried {
			retried++
		}
		if o.at >= chaos.from && o.at < chaos.to {
			inChaos++
			if o.ok() {
				chaosOK++
			}
		}
	}
	slices.Sort(latencies)
	var table strings.Builder
	row := func(name, value string) { fmt.Fprintf(&table, "| %s | %s |\n", name, value) }
	table.WriteString("\n| Measure | Result |\n|---|---|\n")
	row("Load", fmt.Sprintf("%d calls/s for %s (%d calls, %d streamed)",
		settings.rate, settings.duration, len(outcomes), streams))
	row("Achieved rate", fmt.Sprintf("%.1f calls/s", float64(len(outcomes))/elapsed.Seconds()))
	row("Answered (200, streams ended with [DONE])", fmt.Sprintf("%d of %d", ok, len(outcomes)))
	row("Primary provider failing", fmt.Sprintf("%s to %s: %d of %d answered", chaos.from.Round(time.Second),
		chaos.to.Round(time.Second), chaosOK, inChaos))
	row("Replica restarted", fmt.Sprintf(
		"stopped at %s, ready again at %s; %d calls sent to the other replica after a refused connection",
		restartedAt.Round(time.Second), readyAgainAt.Round(time.Second), retried))
	row("Client latency p50 / p95 / p99 (provider takes 50 ms)", fmt.Sprintf("%s / %s / %s",
		percentile(latencies, 0.5).Round(time.Millisecond), percentile(latencies, 0.95).Round(time.Millisecond),
		percentile(latencies, 0.99).Round(time.Millisecond)))
	row("Gateway overhead p50 / p95 / p99", fmt.Sprintf("%.2f / %.2f / %.2f ms", overhead.quantile(0.5)*1000,
		overhead.quantile(0.95)*1000, overhead.quantile(0.99)*1000))
	row("Served under 10 ms of overhead (SLO: 99%)", fmt.Sprintf("%.2f%%", overhead.under(0.01)*100))
	t.Log(table.String())
}
