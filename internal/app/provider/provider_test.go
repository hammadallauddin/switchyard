package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testProvider = "gemini-primary"

// timeoutError is a net.Error that reports a timeout, like a TCP read deadline.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestRetryableStatus(t *testing.T) {
	t.Parallel()
	tests := map[int]bool{
		http.StatusOK:                  false,
		http.StatusBadRequest:          false,
		http.StatusUnauthorized:        false,
		http.StatusForbidden:           false,
		http.StatusNotFound:            false,
		http.StatusRequestTimeout:      true,
		http.StatusTooManyRequests:     true,
		http.StatusInternalServerError: true,
		http.StatusBadGateway:          true,
		http.StatusServiceUnavailable:  true,
		529:                            true, // Anthropic "overloaded"
		600:                            false,
	}
	for status, want := range tests {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, want, RetryableStatus(status))
		})
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	dialRefused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	tests := []struct {
		name          string
		err           error
		wantRetryable bool
	}{
		{name: "context canceled", err: context.Canceled},
		{name: "deadline exceeded", err: context.DeadlineExceeded, wantRetryable: true},
		{
			name:          "client timeout wrapped in url.Error",
			err:           &url.Error{Op: "Post", URL: "https://x", Err: context.DeadlineExceeded},
			wantRetryable: true,
		},
		{name: "canceled wrapped in url.Error", err: &url.Error{Op: "Post", URL: "https://x", Err: context.Canceled}},
		{name: "network timeout", err: timeoutError{}, wantRetryable: true},
		{name: "connection refused", err: &url.Error{Op: "Post", URL: "https://x", Err: dialRefused}, wantRetryable: true},
		{name: "connection reset", err: syscall.ECONNRESET, wantRetryable: true},
		{name: "server closed the connection", err: io.EOF, wantRetryable: true},
		{name: "truncated response", err: io.ErrUnexpectedEOF, wantRetryable: true},
		{name: "anything else", err: errors.New("decode response: invalid character")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Classify(testProvider, tc.err)
			var providerErr *Error
			require.ErrorAs(t, got, &providerErr)
			assert.Equal(t, testProvider, providerErr.Provider)
			assert.Equal(t, tc.wantRetryable, providerErr.Retryable)
			assert.ErrorIs(t, got, tc.err, "the cause stays inspectable")
		})
	}
}

func TestClassify_Nil(t *testing.T) {
	t.Parallel()
	assert.NoError(t, Classify(testProvider, nil))
}

func TestClassify_KeepsAnExistingProviderError(t *testing.T) {
	t.Parallel()
	original := &Error{Provider: testProvider, Status: http.StatusTooManyRequests, Retryable: true}
	got := Classify("other", fmt.Errorf("call: %w", original))
	var providerErr *Error
	require.ErrorAs(t, got, &providerErr)
	assert.Same(t, original, providerErr)
}

func TestError_Message(t *testing.T) {
	t.Parallel()
	cause := errors.New("quota exceeded")
	withStatus := &Error{Provider: testProvider, Status: http.StatusTooManyRequests, Err: cause}
	withoutStatus := &Error{Provider: testProvider, Err: cause}
	assert.Equal(t, "gemini-primary: status 429: quota exceeded", withStatus.Error())
	assert.Equal(t, "gemini-primary: quota exceeded", withoutStatus.Error())
}

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		header string
		want   time.Duration
	}{
		{name: "empty", header: "", want: 0},
		{name: "seconds", header: "17", want: 17 * time.Second},
		{name: "seconds with spaces", header: " 3 ", want: 3 * time.Second},
		{name: "negative seconds", header: "-5", want: 0},
		{name: "http date", header: now.Add(90 * time.Second).Format(http.TimeFormat), want: 90 * time.Second},
		{name: "http date in the past", header: now.Add(-time.Minute).Format(http.TimeFormat), want: 0},
		{name: "garbage", header: "soon", want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, ParseRetryAfter(tc.header, now))
		})
	}
}
