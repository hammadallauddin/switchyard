package rest

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/tenancy"
)

// teamLimiter takes a token from a team's bucket; valkey.Limiter is one.
type teamLimiter interface {
	Allow(ctx context.Context, teamID string, limits tenancy.Limits) (bool, time.Duration, error)
}

// RateLimit holds each team to its requests a second and burst. When the
// limiter itself fails, requests are let through (fail open) and a warning
// is logged: a limiter outage must not become a gateway outage.
type RateLimit struct {
	limiter  teamLimiter
	observer GatewayObserver // nil tells no one
	log      *slog.Logger
}

// NewRateLimit returns the guard over limiter; observer (nil for none) is
// told of each refusal and limiter failure.
func NewRateLimit(limiter teamLimiter, observer GatewayObserver, log *slog.Logger) *RateLimit {
	return &RateLimit{limiter: limiter, observer: observer, log: log}
}

// guard runs after KeyAuth, which puts the caller in the context.
func (l *RateLimit) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, ok := CallerFrom(r.Context())
		if !ok {
			next(w, r) // no team, nothing to limit (keys are off)
			return
		}
		team := caller.Team
		allowed, wait, err := l.limiter.Allow(r.Context(), team.ID, team.Limits)
		if err != nil {
			l.log.WarnContext(r.Context(), "rate limiter unavailable; letting the request through",
				slog.String("team", team.Slug), slog.Any("error", err))
			if l.observer != nil {
				l.observer.RateLimiterFailed(r.Context())
			}
			next(w, r)
			return
		}
		if !allowed {
			if l.observer != nil {
				l.observer.RateLimited(r.Context(), team.Slug)
			}
			w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
			writeError(w, http.StatusTooManyRequests, codeRateLimitExceeded,
				"rate limit exceeded for team "+team.Slug+"; retry after the time in Retry-After")
			return
		}
		next(w, r)
	}
}

// retryAfterSeconds rounds wait up to whole seconds, at least one, as
// Retry-After needs.
func retryAfterSeconds(wait time.Duration) int {
	return max(1, int(math.Ceil(wait.Seconds())))
}
