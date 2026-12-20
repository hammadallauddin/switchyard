package platform

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"
)

type logAttrsKey struct{}

// logAttrs collects attributes that handlers add to a request's access line.
// accessLogBaseAttrs counts method, path, status and duration_ms.
const accessLogBaseAttrs = 4

type logAttrs struct {
	mu    sync.Mutex
	attrs []slog.Attr
}

// AddLogAttrs adds attributes to the request's access line (no-op outside
// AccessLog).
func AddLogAttrs(ctx context.Context, attrs ...slog.Attr) {
	extra, ok := ctx.Value(logAttrsKey{}).(*logAttrs)
	if !ok {
		return
	}
	extra.mu.Lock()
	defer extra.mu.Unlock()
	extra.attrs = append(extra.attrs, attrs...)
}

// AccessLog logs one INFO line per request (method, path, status, duration
// and AddLogAttrs extras), except for the skip paths.
func AccessLog(log *slog.Logger, skip ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slices.Contains(skip, r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			extra := &logAttrs{}
			recorder := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(recorder, r.WithContext(context.WithValue(r.Context(), logAttrsKey{}, extra)))

			extra.mu.Lock()
			attrs := make([]slog.Attr, 0, accessLogBaseAttrs+len(extra.attrs))
			attrs = append(attrs,
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", recorder.statusOrOK()),
				slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			)
			attrs = append(attrs, extra.attrs...)
			extra.mu.Unlock()
			log.LogAttrs(r.Context(), slog.LevelInfo, "request", attrs...)
		})
	}
}

// statusRecorder records the status and keeps streaming working.
type statusRecorder struct {
	http.ResponseWriter

	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Flush passes through so streamed responses aren't buffered.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusRecorder) statusOrOK() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}
