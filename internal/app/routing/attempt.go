package routing

import (
	"errors"
	"fmt"
	"time"
)

// Attempt outcomes the router records itself, without calling a provider.
var (
	ErrProviderNotConfigured = errors.New("provider not configured")
	ErrCircuitOpen           = errors.New("circuit open")
)

// Attempt is one try of one route entry, kept so a failed request can say
// what was tried.
type Attempt struct {
	Provider string
	Model    string
	Status   int // the provider's HTTP status; 0 when no response arrived
	Err      error
	Latency  time.Duration
}

// ExhaustedError means every entry of the route failed or was skipped.
type ExhaustedError struct {
	Attempts []Attempt
}

// Error names how many attempts failed and the last failure.
func (e *ExhaustedError) Error() string {
	if len(e.Attempts) == 0 {
		return "route has no entries"
	}
	last := e.Attempts[len(e.Attempts)-1]
	return fmt.Sprintf("all %d attempts failed, last: %s: %v", len(e.Attempts), last.Provider, last.Err)
}

// Unwrap returns the last attempt's error.
func (e *ExhaustedError) Unwrap() error {
	if len(e.Attempts) == 0 {
		return nil
	}
	return e.Attempts[len(e.Attempts)-1].Err
}
