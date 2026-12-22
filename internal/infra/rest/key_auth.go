package rest

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/hammadallauddin/switchyard/internal/app/access"
)

// notReadyRetryAfter is the Retry-After, in seconds, of a 503 sent before
// the first access snapshot has loaded.
const notReadyRetryAfter = "1"

// keySource gives the current access snapshot; *access.Store is one.
type keySource interface {
	Current() *access.Snapshot
}

// KeyAuth guards the gateway: callers send "Authorization: Bearer <team
// API key>". The key is checked against the in-memory access snapshot, and
// the caller's team is put in the request context for the handlers.
type KeyAuth struct {
	keys keySource
	now  func() time.Time
}

// NewKeyAuth returns the guard over keys.
func NewKeyAuth(keys keySource, now func() time.Time) *KeyAuth {
	return &KeyAuth{keys: keys, now: now}
}

// teamKey is the context key of the caller's team.
type teamKey struct{}

// TeamFrom returns the team KeyAuth authenticated, if any.
func TeamFrom(ctx context.Context) (access.Team, bool) {
	team, ok := ctx.Value(teamKey{}).(access.Team)
	return team, ok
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
		team, err := snapshot.Authenticate(given, a.now())
		if !ok || err != nil {
			writeError(w, http.StatusUnauthorized, codeInvalidAPIKey, "invalid API key")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), teamKey{}, team)))
	}
}
