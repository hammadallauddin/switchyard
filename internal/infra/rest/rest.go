//	@title			Switchyard API
//	@version		1.0
//	@description	OpenAI-compatible LLM gateway with retries and provider fallback.
//	@license.name	Apache-2.0
//	@BasePath		/

//	@securityDefinitions.apikey	TeamKey
//	@in							header
//	@name						Authorization
//	@description				"Bearer " followed by a team API key (sk-sy-...), issued through the admin API.

//	@securityDefinitions.apikey	AdminToken
//	@in							header
//	@name						Authorization
//	@description				"Bearer " followed by the admin token.

// Package rest is the service's HTTP edge.
//
//   - rest.go: the route table, every endpoint in one place;
//   - <name>_controller.go: one controller per area, its handlers documented
//     with swag comments (make docs turns them into api/openapi);
//   - wire.go: the JSON shapes (DTOs) and their mapping to the domain;
//   - errors.go: the error shape and codes.
package rest

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/hammadallauddin/switchyard/internal/platform"
)

// headerRequestID carries the request's ID, taken from the client when it
// sends a sensible one.
const headerRequestID = "X-Request-ID"

// Controllers holds every controller the route table calls. A new
// controller is a new field here, built in cmd/service.
type Controllers struct {
	Health  *HealthController
	Chat    *ChatController
	Docs    *DocsController
	Metrics *MetricsController
	Admin   *AdminController  // nil when the control plane is off: its routes are left out
	Ledger  *LedgerController // nil when the control plane is off: its routes are left out
	Keys    *KeyAuth          // nil when the control plane is off: the gateway is open
	Limits  *RateLimit        // nil when the control plane is off: no rate limits
	// Requests is told about every request (metrics); nil tells no one.
	Requests RequestObserver
	// Tracing traces every request; the zero value traces nothing.
	Tracing Tracing
}

// route is one endpoint: a method and path, and the controller function
// that answers it. Quiet routes are left out of the access log (probes and
// scrapers call them every few seconds). Internal routes are for the
// platform inside the network, refused at the edge and left out of the
// API docs.
type route struct {
	Method   string
	Path     string
	Handler  http.HandlerFunc
	Quiet    bool
	Internal bool
}

// NewHandler returns the service's HTTP handler: every route in the table,
// wrapped in request IDs, the access log and the request observer.
func NewHandler(logger *slog.Logger, controllers Controllers) http.Handler {
	mux := http.NewServeMux()
	var quiet []string
	for _, r := range routes(controllers) {
		mux.HandleFunc(r.Method+" "+r.Path, r.Handler)
		if r.Quiet {
			quiet = append(quiet, r.Path)
		}
	}
	return observe(controllers.Requests, controllers.Tracing, withRequestID(platform.AccessLog(logger, quiet...)(mux)))
}

// routes is the route table: to add an endpoint, add a line here and the
// controller function it names (with its swag comment), then run make docs.
func routes(c Controllers) []route { //nolint:varnamelen // c is read once per line of the table
	table := []route{
		{Method: http.MethodGet, Path: "/health", Handler: c.Health.live, Quiet: true},
		{Method: http.MethodGet, Path: "/ready", Handler: c.Health.ready, Quiet: true},
		{Method: http.MethodPost, Path: "/v1/chat/completions", Handler: c.withKey(c.Chat.chatCompletions)},
		{Method: http.MethodGet, Path: "/openapi.yaml", Handler: c.Docs.spec},
		{Method: http.MethodGet, Path: "/docs", Handler: c.Docs.swaggerUI},
		{Method: http.MethodGet, Path: "/metrics", Handler: c.Metrics.scrape, Quiet: true, Internal: true},
	}
	if c.Admin != nil {
		guard := c.Admin.auth.guard
		table = append(table,
			route{Method: http.MethodGet, Path: "/admin/v1/teams", Handler: guard(c.Admin.listTeams)},
			route{Method: http.MethodPost, Path: "/admin/v1/teams", Handler: guard(c.Admin.createTeam)},
			route{Method: http.MethodGet, Path: "/admin/v1/teams/{id}", Handler: guard(c.Admin.getTeam)},
			route{Method: http.MethodPatch, Path: "/admin/v1/teams/{id}", Handler: guard(c.Admin.updateTeam)},
			route{Method: http.MethodPost, Path: "/admin/v1/teams/{id}/archive", Handler: guard(c.Admin.archiveTeam)},
			route{Method: http.MethodGet, Path: "/admin/v1/teams/{id}/keys", Handler: guard(c.Admin.listKeys)},
			route{Method: http.MethodPost, Path: "/admin/v1/teams/{id}/keys", Handler: guard(c.Admin.issueKey)},
			route{Method: http.MethodPost, Path: "/admin/v1/keys/{id}/revoke", Handler: guard(c.Admin.revokeKey)},
		)
		if c.Ledger != nil {
			table = append(table,
				route{Method: http.MethodGet, Path: "/admin/v1/spend/month-to-date", Handler: guard(c.Ledger.monthToDate)},
				route{Method: http.MethodGet, Path: "/admin/v1/reports/spend", Handler: guard(c.Ledger.spendReport)},
				route{Method: http.MethodGet, Path: "/admin/v1/keys/last-used", Handler: guard(c.Ledger.keysLastUsed)},
			)
		}
	}
	return table
}

// withRequestID gives every request an X-Request-ID, echoed in the
// response: the client's own if it looks sane, otherwise a new one.
// withKey guards a gateway handler with the team key, then the team's rate
// limit, when the control plane is on.
func (c Controllers) withKey(handler http.HandlerFunc) http.HandlerFunc {
	if c.Limits != nil {
		handler = c.Limits.guard(handler)
	}
	if c.Keys != nil {
		handler = c.Keys.guard(handler)
	}
	return handler
}

func withRequestID(next http.Handler) http.Handler {
	saneID := regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(headerRequestID)
		if !saneID.MatchString(id) {
			id = rand.Text()
			r.Header.Set(headerRequestID, id)
		}
		w.Header().Set(headerRequestID, id)
		next.ServeHTTP(w, r)
	})
}
