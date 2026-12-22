package rest

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/app/spending"
)

// Error codes the gateway returns, in OpenAI's error shape.
const (
	codeInvalidRequest      = "invalid_request"
	codeRequestTooLarge     = "request_too_large"
	codeUpstreamUnavailable = "upstream_unavailable"
	codeUpstreamRejected    = "upstream_rejected"
	codeUpstreamError       = "upstream_error"
	codeInternal            = "internal_error"
	codeUnauthorized        = "unauthorized"
	codeTooManyAttempts     = "too_many_attempts"
	codeNotFound            = "not_found"
	codeConflict            = "conflict"
	codeInvalidAPIKey       = "invalid_api_key"
	codeNotReady            = "not_ready"
	codeRateLimitExceeded   = "rate_limit_exceeded"
	codeBudgetExceeded      = "budget_exceeded"
	codeBudgetUnavailable   = "budget_unavailable"

	typeInvalidRequest = "invalid_request_error"
	typeUpstream       = "upstream_error"
	typeServer         = "server_error"
)

// errorBody is every error answer, in OpenAI's shape.
type errorBody struct {
	Error wireError `json:"error"`
} //	@name	ErrorResponse

// wireError says what went wrong.
type wireError struct {
	Message string `json:"message"`
	Type    string `enums:"invalid_request_error,upstream_error,server_error" json:"type"`
	// invalid_request, request_too_large, invalid_api_key, unauthorized, too_many_attempts,
	// not_found, conflict, not_ready, rate_limit_exceeded, budget_exceeded, budget_unavailable,
	// upstream_unavailable, upstream_rejected, upstream_error
	// or internal_error.
	Code string `json:"code"`
	// Every provider tried, when they all failed.
	Attempts []wireAttempt `json:"attempts,omitempty"`
} //	@name	Error

// wireAttempt tells the client which providers were tried and why each failed.
type wireAttempt struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Status   int    `json:"status,omitempty"`
	Error    string `json:"error"`
} //	@name	Attempt

// writeError writes an error response in OpenAI's shape.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: wireError{Message: message, Type: errorType(status), Code: code}})
}

// writeRouteError answers a request whose route failed, or was refused
// before it started.
func writeRouteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, spending.ErrBudgetExceeded):
		writeError(w, http.StatusTooManyRequests, codeBudgetExceeded, "the team's monthly budget is used up")
		return
	case errors.Is(err, spending.ErrBudgetUnavailable):
		writeError(w, http.StatusServiceUnavailable, codeBudgetUnavailable,
			"the budget store is unavailable; try again shortly")
		return
	}
	if exhausted, ok := errors.AsType[*routing.ExhaustedError](err); ok {
		writeJSON(w, http.StatusBadGateway, errorBody{Error: wireError{
			Message:  "every provider for this model failed",
			Type:     typeUpstream,
			Code:     codeUpstreamUnavailable,
			Attempts: toWireAttempts(exhausted.Attempts),
		}})
		return
	}
	if rejected, ok := errors.AsType[*provider.Error](err); ok {
		writeError(w, http.StatusBadGateway, codeUpstreamRejected, "the provider rejected the request: "+rejected.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
}

func toWireAttempts(attempts []routing.Attempt) []wireAttempt {
	wire := make([]wireAttempt, len(attempts))
	for i, attempt := range attempts {
		wire[i] = wireAttempt{Provider: attempt.Provider, Model: attempt.Model, Status: attempt.Status}
		if attempt.Err != nil {
			wire[i].Error = attempt.Err.Error()
		}
	}
	return wire
}

func errorType(status int) string {
	switch {
	case status < http.StatusInternalServerError:
		return typeInvalidRequest
	case status == http.StatusBadGateway:
		return typeUpstream
	default:
		return typeServer
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n')) // the client may have gone; nothing else to do
}
