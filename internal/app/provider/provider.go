// Package provider is the port every LLM provider adapter implements, plus
// the error type the router uses to decide whether to retry, fall back or
// give up.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// ErrStreamingUnsupported is returned by Stream until streaming lands in
// Phase 2.
var ErrStreamingUnsupported = errors.New("streaming is not supported yet")

// Provider is one configured provider instance, such as "gemini-primary".
// Errors from Chat and Stream are *Error, so callers can read Retryable.
type Provider interface {
	// Name is the instance name that routes refer to.
	Name() string
	// Chat sends the request and waits for the whole answer.
	Chat(ctx context.Context, request chat.Request) (chat.Response, error)
	// Stream sends the request and returns its chunks; the channel closes
	// after the last chunk or when ctx is done.
	Stream(ctx context.Context, request chat.Request) (<-chan chat.Chunk, error)
}

// Error is a failed provider call. Retryable says whether the same call may
// succeed if tried again or on another provider; RetryAfter is the wait the
// provider asked for, zero when it gave none.
type Error struct {
	Provider   string
	Status     int // HTTP status; 0 when no response arrived
	Retryable  bool
	RetryAfter time.Duration
	Err        error
}

// Error names the provider and, when there was a response, its status.
func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("%s: %v", e.Provider, e.Err)
	}
	return fmt.Sprintf("%s: status %d: %v", e.Provider, e.Status, e.Err)
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// RetryableStatus reports whether an HTTP status is worth retrying: request
// timeout (408), rate limited (429) and every server error (5xx).
func RetryableStatus(status int) bool {
	return status == http.StatusRequestTimeout ||
		status == http.StatusTooManyRequests ||
		(status >= http.StatusInternalServerError && status <= 599)
}

// Classify turns an error from a call that got no HTTP response into an
// *Error. Timeouts and connection failures are retryable; a cancelled
// context is not, because the caller has gone. An *Error anywhere in the
// chain is returned unchanged.
func Classify(provider string, err error) error {
	if err == nil {
		return nil
	}
	if providerErr, ok := errors.AsType[*Error](err); ok {
		return providerErr
	}
	return &Error{Provider: provider, Retryable: retryableTransportError(err), Err: err}
}

// retryableTransportError reports whether err is a timeout or a broken
// connection rather than a cancellation or a bug.
func retryableTransportError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return true
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return true
	}
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// ParseRetryAfter reads a Retry-After header, given as seconds or as an HTTP
// date relative to now. It returns zero when the header is empty, invalid
// or in the past.
func ParseRetryAfter(header string, now time.Time) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(header); err == nil {
		return max(0, time.Duration(seconds)*time.Second)
	}
	if date, err := http.ParseTime(header); err == nil {
		return max(0, date.Sub(now))
	}
	return 0
}
