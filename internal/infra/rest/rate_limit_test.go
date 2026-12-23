package rest

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/access"
	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
)

var errValkeyDown = errors.New("valkey down")

// fakeLimiter answers every Allow the same way and remembers the team.
type fakeLimiter struct {
	allowed bool
	wait    time.Duration
	err     error
	team    string
}

func (f *fakeLimiter) Allow(_ context.Context, teamID string, _ tenancy.Limits) (bool, time.Duration, error) {
	f.team = teamID
	return f.allowed, f.wait, f.err
}

// limitEvents records what the rate limit tells its observer.
type limitEvents struct {
	limited []string
	failed  int
}

func (l *limitEvents) Overhead(context.Context, time.Duration) {}
func (l *limitEvents) RateLimited(_ context.Context, team string) {
	l.limited = append(l.limited, team)
}
func (l *limitEvents) RateLimiterFailed(context.Context) { l.failed++ }

func serveLimited(t *testing.T, limiter *fakeLimiter, logs *bytes.Buffer, withTeam bool) *httptest.ResponseRecorder {
	t.Helper()
	recorder, _ := serveObserved(t, limiter, logs, withTeam)
	return recorder
}

func serveObserved(
	t *testing.T, limiter *fakeLimiter, logs *bytes.Buffer, withTeam bool,
) (*httptest.ResponseRecorder, *limitEvents) {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", nil)
	if withTeam {
		caller := access.Caller{KeyID: "key-1", Team: access.Team{
			ID: "team-1", Slug: "support-assist", Limits: tenancy.Limits{RPS: 1, Burst: 1},
		}}
		request = request.WithContext(context.WithValue(request.Context(), callerKey{}, caller))
	}
	recorder := httptest.NewRecorder()
	events := &limitEvents{}
	guard := NewRateLimit(limiter, events, slog.New(slog.NewJSONHandler(logs, nil))).guard
	guard(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })(recorder, request)
	return recorder, events
}

func TestRateLimit_TellsTheObserver(t *testing.T) {
	t.Parallel()
	_, denied := serveObserved(t, &fakeLimiter{wait: time.Second}, &bytes.Buffer{}, true)
	assert.Equal(t, []string{"support-assist"}, denied.limited, "refusals are counted by team slug")
	_, down := serveObserved(t, &fakeLimiter{err: errValkeyDown}, &bytes.Buffer{}, true)
	assert.Equal(t, 1, down.failed)
	assert.Empty(t, down.limited)
}

func TestRateLimit_Guard(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		limiter        fakeLimiter
		withTeam       bool
		wantStatus     int
		wantRetryAfter string
		wantWarning    bool
	}{
		"allowed": {limiter: fakeLimiter{allowed: true}, withTeam: true, wantStatus: http.StatusOK},
		"denied": {
			limiter: fakeLimiter{wait: 1500 * time.Millisecond}, withTeam: true,
			wantStatus: http.StatusTooManyRequests, wantRetryAfter: "2",
		},
		"denied briefly": {
			limiter: fakeLimiter{wait: time.Millisecond}, withTeam: true,
			wantStatus: http.StatusTooManyRequests, wantRetryAfter: "1",
		},
		"limiter down": {
			limiter: fakeLimiter{err: errValkeyDown}, withTeam: true, wantStatus: http.StatusOK, wantWarning: true,
		},
		"no team, no limit": {limiter: fakeLimiter{}, wantStatus: http.StatusOK},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			limiter := tc.limiter
			recorder := serveLimited(t, &limiter, &logs, tc.withTeam)

			require.Equal(t, tc.wantStatus, recorder.Code)
			assert.Equal(t, tc.wantRetryAfter, recorder.Header().Get("Retry-After"))
			assert.Equal(t, tc.wantWarning, bytes.Contains(logs.Bytes(), []byte("rate limiter unavailable")))
			if tc.withTeam {
				assert.Equal(t, "team-1", limiter.team, "the bucket is the team's")
			}
		})
	}
}
