// Package rest is the service's HTTP edge: rest.go lists every endpoint
// the service serves, in one place.
package rest

import (
	"log/slog"
	"net/http"

	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
	// pathHealth answers while the process is alive.
	pathHealth = "/healthz"
	// pathReady answers while the service can take traffic.
	pathReady = "/readyz"
)

// NewHandler returns the service's HTTP handler: every endpoint, wrapped in
// the access log. Health checks are served but not logged, since probes
// call them every few seconds.
func NewHandler(logger *slog.Logger, health http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET "+pathHealth, health)
	mux.Handle("GET "+pathReady, health)
	return platform.AccessLog(logger, pathHealth, pathReady)(mux)
}
