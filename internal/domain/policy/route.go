// Package policy holds the rules traffic follows. A route is the chain of
// provider entries a request is tried on, in order.
package policy

import (
	"errors"
	"fmt"
	"time"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

// Validation errors returned by Route.Validate, wrapped with the field they concern.
var (
	ErrMissingAlias           = errors.New("alias is required")
	ErrEmptyChain             = errors.New("at least one entry is required")
	ErrInvalidTimeout         = errors.New("attempt timeout must be positive")
	ErrMissingProvider        = errors.New("provider is required")
	ErrMissingModel           = errors.New("model is required")
	ErrInvalidMaxOutputTokens = errors.New("max output tokens must be positive")
	ErrNegativePrice          = errors.New("price must not be negative")
)

// Route is the chain of entries tried in order, each attempt bounded by
// AttemptTimeout. Alias names it in logs and errors.
type Route struct {
	Alias          string
	AttemptTimeout time.Duration
	Entries        []Entry
}

// Entry is one step of a route's chain: a provider instance (such as
// "gemini-primary") and the model and limits to call it with.
type Entry struct {
	Provider        string
	Model           string
	MaxOutputTokens int
	Reasoning       chat.Reasoning
	Price           budget.Price // what the model charges; zero for a free tier
}

// Price returns the price of the entry that served provider and model, and
// whether one did.
func (r Route) Price(provider, model string) (budget.Price, bool) {
	for _, entry := range r.Entries {
		if entry.Provider == provider && entry.Model == model {
			return entry.Price, true
		}
	}
	return budget.Price{}, false
}

// Estimate is the most a request can cost on the route: the costliest
// entry, at its capped output limit, since any entry may end up serving it.
func (r Route) Estimate(request chat.Request) budget.Micros {
	prompt := budget.EstimatePromptTokens(request.Messages)
	var most budget.Micros
	for _, entry := range r.Entries {
		most = max(most, entry.Price.Estimate(prompt, budget.CapMaxTokens(request.MaxTokens, entry.MaxOutputTokens)))
	}
	return most
}

// Validate reports every problem with the route, each wrapped with its field.
func (r Route) Validate() error {
	var errs []error
	if r.Alias == "" {
		errs = append(errs, fmt.Errorf("alias: %w", ErrMissingAlias))
	}
	if r.AttemptTimeout <= 0 {
		errs = append(errs, fmt.Errorf("attempt_timeout: %w", ErrInvalidTimeout))
	}
	if len(r.Entries) == 0 {
		errs = append(errs, fmt.Errorf("entries: %w", ErrEmptyChain))
	}
	for i, entry := range r.Entries {
		if err := entry.validate(); err != nil {
			errs = append(errs, fmt.Errorf("entries[%d]: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

func (e Entry) validate() error {
	var errs []error
	if e.Provider == "" {
		errs = append(errs, fmt.Errorf("provider: %w", ErrMissingProvider))
	}
	if e.Model == "" {
		errs = append(errs, fmt.Errorf("model: %w", ErrMissingModel))
	}
	if e.MaxOutputTokens <= 0 {
		errs = append(errs, fmt.Errorf("max_output_tokens: %w", ErrInvalidMaxOutputTokens))
	}
	if !e.Reasoning.Valid() {
		errs = append(errs, fmt.Errorf("reasoning %q: %w", e.Reasoning, chat.ErrInvalidReasoning))
	}
	if e.Price.InputPer1M < 0 || e.Price.OutputPer1M < 0 {
		errs = append(errs, fmt.Errorf("price: %w", ErrNegativePrice))
	}
	return errors.Join(errs...)
}
