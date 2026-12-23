package rest

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// RequestObserver is told about every request, for metrics.
type RequestObserver interface {
	RequestStarted(ctx context.Context)
	// RequestFinished reports the route pattern that served the request
	// ("unmatched" when none did), its method, status and duration.
	RequestFinished(ctx context.Context, route, method string, status int, elapsed time.Duration)
}

// GatewayObserver is told about the gateway's own work, for metrics.
type GatewayObserver interface {
	// Overhead is the time a served chat request spent outside the router
	// (key check, rate limit, budget, encoding): the gateway's cost.
	Overhead(ctx context.Context, overhead time.Duration)
	RateLimited(ctx context.Context, team string)
	RateLimiterFailed(ctx context.Context)
}

// unmatched labels requests no route served.
const unmatched = "unmatched"

// startKey is the context key of the time a request arrived.
type startKey struct{}

// observe tells observer about every request, and records when each one
// arrived for the handlers that measure overhead.
func observe(observer RequestObserver, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := context.WithValue(r.Context(), startKey{}, start)
		r = r.WithContext(ctx)
		if observer == nil {
			next.ServeHTTP(w, r)
			return
		}
		observer.RequestStarted(ctx)
		recorder := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		route := unmatched
		if _, path, ok := strings.Cut(r.Pattern, " "); ok { // the mux set "METHOD /path"
			route = path
		}
		observer.RequestFinished(ctx, route, r.Method, recorder.statusOrOK(), time.Since(start))
	})
}

// arrivedAt is when the request arrived; now, when observe did not run.
func arrivedAt(ctx context.Context) time.Time {
	if start, ok := ctx.Value(startKey{}).(time.Time); ok {
		return start
	}
	return time.Now()
}

// statusWriter records the status and keeps streaming working.
type statusWriter struct {
	http.ResponseWriter

	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b) //nolint:wrapcheck // the writer's own error, as net/http returns it
}

// Flush passes through so streamed responses aren't buffered.
func (s *statusWriter) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusWriter) statusOrOK() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}
