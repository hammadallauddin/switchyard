// Package rest is the service's HTTP edge. rest.go lists every endpoint
// the service serves, in one place; each endpoint's handler lives in a
// controller file (chat_controller.go, docs_controller.go), and the JSON
// shapes in wire.go.
package rest

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
	// pathHealth answers while the process is alive.
	pathHealth = "/healthz"
	// pathReady answers while the service can take traffic.
	pathReady = "/readyz"
	// headerRequestID carries the request's ID, taken from the client when
	// it sends a sensible one.
	headerRequestID = "X-Request-ID"
)

// The endpoints, as "METHOD /path"; api/openapi/switchyard.yaml documents
// the same list, and a test keeps the two in step.
const (
	routeHealth = "GET " + pathHealth
	routeReady  = "GET " + pathReady
	routeChat   = "POST /v1/chat/completions"
	routeSpec   = "GET /openapi.yaml"
	routeDocs   = "GET /docs"
)

// NewHandler returns the service's HTTP handler: every endpoint, wrapped in
// request IDs and the access log. Health checks are served but not logged,
// since probes call them every few seconds.
func NewHandler(logger *slog.Logger, health http.Handler, chatController *ChatController) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(routeHealth, health)
	mux.Handle(routeReady, health)
	mux.HandleFunc(routeChat, chatController.chatCompletions)
	mux.HandleFunc(routeSpec, spec)
	mux.HandleFunc(routeDocs, docs)
	return withRequestID(platform.AccessLog(logger, pathHealth, pathReady)(mux))
}

// endpoints lists every route NewHandler registers.
func endpoints() []string {
	return []string{routeHealth, routeReady, routeChat, routeSpec, routeDocs}
}

// withRequestID gives every request an X-Request-ID, echoed in the
// response: the client's own if it looks sane, otherwise a new one.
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
