// Package usage is the record of one gateway call: who made it, which model
// answered, the tokens it used and what it cost. The gateway publishes one
// event per call; the ledger (Phase 6) totals them.
package usage

import (
	"errors"
	"fmt"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
)

// SchemaVersion is the version of the event's shape; consumers check it.
const SchemaVersion = 1

// Problems Validate reports.
var (
	ErrMissingField   = errors.New("is required")
	ErrNegativeAmount = errors.New("must not be negative")
)

// Event records one gateway call.
type Event struct {
	// ID is unique to the event; consumers deduplicate redeliveries by it.
	// RequestID comes from the client, so it may repeat.
	ID        string
	RequestID string
	TeamID    string
	KeyID     string
	// Provider and Model answered; empty when every attempt failed.
	Provider string
	Model    string

	PromptTokens     int
	CompletionTokens int // includes ReasoningTokens
	ReasoningTokens  int
	Cost             budget.Micros
	// UsageEstimated means the provider gave no token counts (a broken
	// stream), so they and the cost are the gateway's estimate.
	UsageEstimated bool

	Status        int // the HTTP status the client got
	Latency       time.Duration
	FallbackCount int // attempts before the one that answered
	Streamed      bool
	OccurredAt    time.Time
}

// Validate reports every problem with the event.
func (e Event) Validate() error {
	var errs []error
	for name, value := range map[string]string{
		"event_id": e.ID, "request_id": e.RequestID, "team_id": e.TeamID, "key_id": e.KeyID,
	} {
		if value == "" {
			errs = append(errs, fmt.Errorf("%s %w", name, ErrMissingField))
		}
	}
	if e.OccurredAt.IsZero() {
		errs = append(errs, fmt.Errorf("occurred_at %w", ErrMissingField))
	}
	amounts := map[string]int64{
		"prompt_tokens": int64(e.PromptTokens), "completion_tokens": int64(e.CompletionTokens),
		"reasoning_tokens": int64(e.ReasoningTokens), "cost_micros": int64(e.Cost),
		"latency": int64(e.Latency), "fallback_count": int64(e.FallbackCount),
	}
	for name, value := range amounts {
		if value < 0 {
			errs = append(errs, fmt.Errorf("%s %w", name, ErrNegativeAmount))
		}
	}
	return errors.Join(errs...)
}
