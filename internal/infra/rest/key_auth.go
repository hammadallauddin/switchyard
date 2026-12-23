package rest

import (
	"context"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/hammadallauddin/switchyard/internal/app/access"
)

// attrTeam names the calling team (its slug) on the request's span.
const attrTeam = attribute.Key("switchyard.team")

// notReadyRetryAfter is the Retry-After, in seconds, of a 503 sent before
// the first access snapshot has loaded.
const notReadyRetryAfter = "1"

// keySource gives the current access snapshot; *access.Store is one.
type keySource interface {
	Current() *access.Snapshot
}

// KeyAuth guards the gateway: callers send "Authorization: Bearer <team
// API key>". The key is checked against the in-memory access snapshot, and
// the caller (key and team) is put in the request context for the handlers.
type KeyAuth struct {
	keys keySource
	now  func() time.Time
}

// NewKeyAuth returns the guard over keys.
func NewKeyAuth(keys keySource, now func() time.Time) *KeyAuth {
	return &KeyAuth{keys: keys, now: now}
}

// callerKey is the context key of the caller.
type callerKey struct{}

// CallerFrom returns the caller KeyAuth authenticated, if any.
func CallerFrom(ctx context.Context) (access.Caller, bool) {
	caller, ok := ctx.Value(callerKey{}).(access.Caller)
	return caller, ok
}

// guard lets a request through to next only with an active team key.
func (a *KeyAuth) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		snapshot := a.keys.Current()
		if snapshot == nil {
			w.Header().Set("Retry-After", notReadyRetryAfter)
			writeError(w, http.StatusServiceUnavailable, codeNotReady, "the gateway is starting; try again shortly")
			return
		}
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), bearerPrefix)
		caller, err := snapshot.Authenticate(given, a.now())
		if !ok || err != nil {
			writeError(w, http.StatusUnauthorized, codeInvalidAPIKey, "invalid API key")
			return
		}
		trace.SpanFromContext(r.Context()).SetAttributes(attrTeam.String(caller.Team.Slug))
		next(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller)))
	}
}
