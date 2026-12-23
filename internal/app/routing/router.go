package routing

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
)

// Default router options.
const (
	defaultRetries           = 1
	defaultBackoffBase       = 200 * time.Millisecond
	defaultBackoffMax        = 2 * time.Second
	defaultBreakerFailures   = 5
	defaultBreakerCooldown   = 30 * time.Second
	defaultRequestTimeout    = 120 * time.Second
	defaultStreamIdleTimeout = 30 * time.Second
)

var (
	errNoFirstChunk = errors.New("stream ended before its first chunk")
	errStreamIdle   = errors.New("stream stalled")
)

// Options tune the router. DefaultOptions gives working values.
type Options struct {
	Retries           int           // extra tries of the same entry after a retryable failure
	BackoffBase       time.Duration // wait before the first retry, doubled for each one after
	BackoffMax        time.Duration // longest wait; a provider asking for longer is skipped instead
	BreakerFailures   int           // consecutive retryable failures that open a provider's breaker
	BreakerCooldown   time.Duration // how long an open breaker refuses before a trial
	RequestTimeout    time.Duration // bounds the whole chain; for streams, until the first chunk
	StreamIdleTimeout time.Duration // the longest gap between chunks once a stream has started

	Now    func() time.Time                                 // nil means time.Now
	Sleep  func(ctx context.Context, d time.Duration) error // nil waits for d or ctx
	Random func() float64                                   // nil means rand.Float64; for backoff jitter
	Tracer trace.Tracer                                     // traces each provider attempt; nil traces nothing
}

// Router sends a request along a route's entries: it retries retryable
// failures with backoff, falls back to the next entry, and skips providers
// whose breaker is open. It is safe for concurrent use.
type Router struct {
	providers map[string]provider.Provider
	breakers  map[string]*Breaker
	opts      Options
}

// Result is a successful non-streaming call.
type Result struct {
	Response chat.Response
	Provider string
	Model    string
	Attempts []Attempt
	// Upstream is the time spent in the router: the attempts and the
	// backoff between them. The rest of a request's time is the gateway's
	// own overhead.
	Upstream time.Duration
}

// Stream is a stream that has delivered its first chunk. Chunks closes
// after the last chunk; a failure after the start arrives as a chunk
// with Err, since a started answer is never switched to another provider.
type Stream struct {
	Chunks   <-chan chat.Chunk
	Provider string
	Model    string
	Attempts []Attempt
	// Upstream is the time the router took to find a first chunk.
	Upstream time.Duration
}

// DefaultOptions returns the router defaults: one retry, 200ms to 2s
// backoff, breakers opening after 5 failures for 30s, a 120s chain and a
// 30s stream idle limit.
func DefaultOptions() Options {
	return Options{
		Retries:           defaultRetries,
		BackoffBase:       defaultBackoffBase,
		BackoffMax:        defaultBackoffMax,
		BreakerFailures:   defaultBreakerFailures,
		BreakerCooldown:   defaultBreakerCooldown,
		RequestTimeout:    defaultRequestTimeout,
		StreamIdleTimeout: defaultStreamIdleTimeout,
	}
}

// New returns a router over the given provider instances, keyed by name.
func New(providers map[string]provider.Provider, opts Options) *Router {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleep
	}
	if opts.Random == nil {
		opts.Random = rand.Float64
	}
	if opts.Tracer == nil {
		opts.Tracer = noop.NewTracerProvider().Tracer("")
	}
	breakers := make(map[string]*Breaker, len(providers))
	for name := range providers {
		breakers[name] = NewBreaker(opts.BreakerFailures, opts.BreakerCooldown, opts.Now)
	}
	return &Router{providers: providers, breakers: breakers, opts: opts}
}

// BreakerStates returns each provider instance's breaker state.
func (r *Router) BreakerStates() map[string]State {
	states := make(map[string]State, len(r.breakers))
	for name, breaker := range r.breakers {
		states[name] = breaker.State()
	}
	return states
}

// Chat sends the request along the route and returns the first answer. A
// provider's non-retryable error (such as a 400) is returned at once as a
// *provider.Error; when every entry fails the error is *ExhaustedError.
func (r *Router) Chat(ctx context.Context, route policy.Route, request chat.Request) (Result, error) {
	start := r.opts.Now()
	chainCtx, cancel := context.WithTimeout(ctx, r.opts.RequestTimeout)
	defer cancel()
	var response chat.Response
	call := func(spanCtx context.Context, p provider.Provider, entry policy.Entry) error {
		attemptCtx, cancelAttempt := context.WithTimeout(spanCtx, route.AttemptTimeout)
		defer cancelAttempt()
		var err error
		response, err = p.Chat(attemptCtx, forEntry(request, entry))
		if err == nil {
			answered(spanCtx, response)
		}
		return err
	}
	entry, attempts, err := r.run(ctx, chainCtx, route, call)
	return Result{
		Response: response, Provider: entry.Provider, Model: entry.Model, Attempts: attempts,
		Upstream: r.opts.Now().Sub(start),
	}, err
}

// Stream sends the request along the route until a provider delivers a
// first chunk; only then is the stream returned. AttemptTimeout bounds the
// wait for each first chunk and RequestTimeout the whole search. After
// that StreamIdleTimeout applies between chunks, and there is no fallback.
func (r *Router) Stream(ctx context.Context, route policy.Route, request chat.Request) (Stream, error) {
	start := r.opts.Now()
	chainCtx, cancel := context.WithTimeout(ctx, r.opts.RequestTimeout)
	defer cancel()
	var chunks <-chan chat.Chunk
	// An attempt's span ends at the first chunk: its time to first token.
	call := func(spanCtx context.Context, p provider.Provider, entry policy.Entry) error {
		streamCtx, cancelStream := context.WithCancel(ctx) // outlives the search
		upstream, err := p.Stream(streamCtx, forEntry(request, entry))
		if err == nil {
			var first chat.Chunk
			first, err = firstChunk(spanCtx, upstream, route.AttemptTimeout, entry.Provider)
			if err == nil {
				chunks = r.forward(streamCtx, first, upstream, cancelStream, entry.Provider)
				return nil
			}
		}
		cancelStream()
		return err
	}
	entry, attempts, err := r.run(ctx, chainCtx, route, call)
	return Stream{
		Chunks: chunks, Provider: entry.Provider, Model: entry.Model, Attempts: attempts,
		Upstream: r.opts.Now().Sub(start),
	}, err
}

// run tries the route's entries in order with call and returns the entry
// that succeeded.
func (r *Router) run(ctx, chainCtx context.Context, route policy.Route,
	call func(context.Context, provider.Provider, policy.Entry) error,
) (policy.Entry, []Attempt, error) {
	var attempts []Attempt
	for _, entry := range route.Entries {
		target, ok := r.providers[entry.Provider]
		if !ok {
			skipped(ctx, entry, ErrProviderNotConfigured)
			attempts = append(attempts, Attempt{Provider: entry.Provider, Model: entry.Model, Err: ErrProviderNotConfigured})
			continue
		}
		tried, settled, err := r.tryEntry(ctx, chainCtx, entry, target, call)
		attempts = append(attempts, tried...)
		if settled {
			return settledResult(route, entry, attempts, err)
		}
		if chainCtx.Err() != nil {
			break
		}
	}
	if ctx.Err() != nil {
		return policy.Entry{}, attempts, fmt.Errorf("route %s: %w", route.Alias, ctx.Err())
	}
	return policy.Entry{}, attempts, &ExhaustedError{Attempts: attempts}
}

// tryEntry calls one entry, retrying retryable failures. settled is true
// when the request needs no other entry: it succeeded, failed for good, or
// the caller left.
func (r *Router) tryEntry(ctx, chainCtx context.Context, entry policy.Entry, target provider.Provider,
	call func(context.Context, provider.Provider, policy.Entry) error,
) (attempts []Attempt, settled bool, err error) {
	breaker := r.breakers[entry.Provider]
	for try := 0; ; try++ {
		if !breaker.Allow() {
			skipped(ctx, entry, ErrCircuitOpen)
			return append(attempts, Attempt{Provider: entry.Provider, Model: entry.Model, Err: ErrCircuitOpen}), false, nil
		}
		spanCtx, span := r.startAttempt(chainCtx, entry, try)
		start := r.opts.Now()
		err := call(spanCtx, target, entry)
		attempt := Attempt{Provider: entry.Provider, Model: entry.Model, Err: err, Latency: r.opts.Now().Sub(start)}
		if err == nil || ctx.Err() != nil { // success, or the caller left: neither is the provider's fault
			endAttempt(span, attempt)
			breaker.Success()
			return append(attempts, attempt), true, ctx.Err()
		}
		providerErr := asProviderError(entry.Provider, err)
		attempt.Status, attempt.Err = providerErr.Status, providerErr
		endAttempt(span, attempt)
		attempts = append(attempts, attempt)
		if !providerErr.Retryable { // the provider answered; the request was at fault
			breaker.Success()
			return attempts, true, providerErr
		}
		breaker.Failure()
		if !r.waitToRetry(chainCtx, try, providerErr) {
			return attempts, false, nil
		}
	}
}

// waitToRetry waits before retry number try and reports whether to retry:
// not after the last retry, when the chain's time is up, or when the
// provider asked for a longer wait than BackoffMax.
func (r *Router) waitToRetry(chainCtx context.Context, try int, failure *provider.Error) bool {
	if chainCtx.Err() != nil || try >= r.opts.Retries || failure.RetryAfter > r.opts.BackoffMax {
		return false
	}
	wait := max(Backoff(try, r.opts.BackoffBase, r.opts.BackoffMax, r.opts.Random), failure.RetryAfter)
	return r.opts.Sleep(chainCtx, wait) == nil
}

// settledResult shapes run's return for an entry that settled the request.
func settledResult(route policy.Route, entry policy.Entry, attempts []Attempt, err error,
) (policy.Entry, []Attempt, error) {
	switch {
	case err == nil:
		return entry, attempts, nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return policy.Entry{}, attempts, fmt.Errorf("route %s: %w", route.Alias, err)
	default:
		return policy.Entry{}, attempts, err
	}
}

// forward relays a started stream: first, then upstream's chunks, ending
// with an error chunk if no chunk arrives for StreamIdleTimeout. It stops
// when ctx is done and calls stop when it finishes.
func (r *Router) forward(ctx context.Context, first chat.Chunk, upstream <-chan chat.Chunk,
	stop context.CancelFunc, name string,
) <-chan chat.Chunk {
	out := make(chan chat.Chunk)
	go func() {
		defer close(out)
		defer stop()
		idle := time.NewTimer(r.opts.StreamIdleTimeout)
		defer idle.Stop()
		for chunk, ok := first, true; ok; chunk, ok = r.nextChunk(ctx, upstream, idle, name) {
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
			if chunk.Err != nil || chunk.FinishReason != "" {
				return
			}
		}
	}()
	return out
}

// nextChunk waits for upstream's next chunk; on a StreamIdleTimeout gap it
// returns an error chunk instead. ok is false when there is nothing more.
func (r *Router) nextChunk(ctx context.Context, upstream <-chan chat.Chunk, idle *time.Timer, name string,
) (chat.Chunk, bool) {
	idle.Reset(r.opts.StreamIdleTimeout)
	select {
	case chunk, ok := <-upstream:
		return chunk, ok
	case <-idle.C:
		return chat.Chunk{Err: &provider.Error{
			Provider: name, Retryable: true,
			Err: fmt.Errorf("%w: no chunk for %s", errStreamIdle, r.opts.StreamIdleTimeout),
		}}, true
	case <-ctx.Done():
		return chat.Chunk{}, false
	}
}

// firstChunk waits up to timeout for a stream's first chunk.
func firstChunk(ctx context.Context, upstream <-chan chat.Chunk, timeout time.Duration, name string,
) (chat.Chunk, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case chunk, ok := <-upstream:
		if !ok {
			return chat.Chunk{}, &provider.Error{Provider: name, Retryable: true, Err: errNoFirstChunk}
		}
		return chunk, chunk.Err
	case <-timer.C:
		return chat.Chunk{}, &provider.Error{
			Provider: name, Retryable: true,
			Err: fmt.Errorf("no first chunk within %s: %w", timeout, context.DeadlineExceeded),
		}
	case <-ctx.Done():
		return chat.Chunk{}, provider.Classify(name, ctx.Err())
	}
}

// forEntry returns the request with the entry's model, output limit and
// reasoning; a smaller limit asked by the client is kept.
func forEntry(request chat.Request, entry policy.Entry) chat.Request {
	request.Model = entry.Model
	request.MaxTokens = budget.CapMaxTokens(request.MaxTokens, entry.MaxOutputTokens)
	if entry.Reasoning != chat.ReasoningDefault {
		request.Reasoning = entry.Reasoning
	}
	return request
}

func asProviderError(name string, err error) *provider.Error {
	providerErr, _ := errors.AsType[*provider.Error](provider.Classify(name, err))
	return providerErr
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
