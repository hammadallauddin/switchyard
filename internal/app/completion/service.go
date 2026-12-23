// Package completion is the gateway's use case: answer a chat request for a
// team within its monthly budget, and record what it used. Before routing,
// the most the request can cost is reserved; after, the reservation becomes
// the real cost of the entry that answered, and a usage event is published.
// A stream is settled when it ends, or with an estimate of what was
// delivered when the client leaves early, exactly once either way.
package completion

import (
	"context"
	"errors"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/hammadallauddin/switchyard/internal/app/access"
	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/app/routing"
	"github.com/hammadallauddin/switchyard/internal/app/spending"
	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
	"github.com/hammadallauddin/switchyard/internal/domain/usage"
)

// statusClientClosed records a call the client abandoned (nginx's 499).
const statusClientClosed = 499

// router sends a request along a route; routing.Router is one.
type router interface {
	Chat(ctx context.Context, route policy.Route, request chat.Request) (routing.Result, error)
	Stream(ctx context.Context, route policy.Route, request chat.Request) (routing.Stream, error)
}

// reserver holds spend against a team's budget; spending.Tracker is one.
type reserver interface {
	Reserve(ctx context.Context, teamID string, limit, amount budget.Micros) (*spending.Reservation, error)
}

// publisher records usage; usagefeed.Publisher is one.
type publisher interface {
	Publish(ctx context.Context, event usage.Event)
}

// Observer is told how calls end, for metrics. Service tells it nothing
// about calls without a caller (keys off).
type Observer interface {
	// CallFinished reports a call that was routed, served or not.
	CallFinished(ctx context.Context, call Finished)
	// BudgetRefused reports a call the team's budget refused (err is
	// spending.ErrBudgetExceeded or ErrBudgetUnavailable).
	BudgetRefused(ctx context.Context, team string, err error)
	// BudgetUsed reports the team's month total, in-flight reservations
	// included, against its monthly limit, at each reservation.
	BudgetUsed(ctx context.Context, team string, spent, limit budget.Micros)
}

// Finished is a routed call: its usage event and the attempts it took.
type Finished struct {
	Team     string // the team's slug
	Event    usage.Event
	Attempts []routing.Attempt
}

// Call is one request to answer.
type Call struct {
	Caller    *access.Caller // nil when keys are off: no budget, no usage event
	RequestID string
	Request   chat.Request
}

// Service answers calls along the configured route.
type Service struct {
	router   router
	route    policy.Route
	budget   reserver
	usage    publisher
	observer Observer
	now      func() time.Time
	newID    func() string
}

// Deps are what the service needs besides its router and route. Budget,
// Usage and Observer may be nil when keys are off.
type Deps struct {
	Budget   reserver
	Usage    publisher
	Observer Observer
	Now      func() time.Time
	NewID    func() string // names each usage event
}

// New returns the service.
func New(router router, route policy.Route, deps Deps) *Service {
	return &Service{
		router: router, route: route, budget: deps.Budget, usage: deps.Usage, observer: deps.Observer,
		now: deps.Now, newID: deps.NewID,
	}
}

// Chat answers call whole.
func (s *Service) Chat(ctx context.Context, call Call) (routing.Result, error) {
	if call.Caller == nil {
		return s.router.Chat(ctx, s.route, call.Request)
	}
	start := s.now()
	reservation, err := s.reserve(ctx, call)
	if err != nil {
		return routing.Result{}, err
	}
	result, err := s.router.Chat(ctx, s.route, call.Request)
	if err != nil {
		reservation.Release(ctx)
		s.record(ctx, call, start, outcome{status: statusOf(ctx, err), attempts: attemptsOf(err)})
		return routing.Result{}, err
	}
	served := outcome{
		status: http.StatusOK, provider: result.Provider, model: result.Model,
		attempts: result.Attempts, usage: result.Response.Usage,
	}
	served.cost = s.cost(result.Provider, result.Model, served.usage)
	reservation.Commit(ctx, served.cost)
	s.record(ctx, call, start, served)
	return result, nil
}

// Stream answers call as a stream. The returned stream's chunks pass
// through unchanged; the call is settled after the last one, or when ctx
// ends because the client left.
func (s *Service) Stream(ctx context.Context, call Call) (routing.Stream, error) {
	if call.Caller == nil {
		return s.router.Stream(ctx, s.route, call.Request)
	}
	start := s.now()
	reservation, err := s.reserve(ctx, call)
	if err != nil {
		return routing.Stream{}, err
	}
	stream, err := s.router.Stream(ctx, s.route, call.Request)
	if err != nil {
		reservation.Release(ctx)
		s.record(ctx, call, start, outcome{status: statusOf(ctx, err), attempts: attemptsOf(err), streamed: true})
		return routing.Stream{}, err
	}
	out := make(chan chat.Chunk)
	go s.relay(ctx, call, start, reservation, stream, out)
	return routing.Stream{
		Chunks: out, Provider: stream.Provider, Model: stream.Model, Attempts: stream.Attempts, Upstream: stream.Upstream,
	}, nil
}

// relay forwards a stream's chunks and settles the call when it is over.
func (s *Service) relay(
	ctx context.Context, call Call, start time.Time, reservation *spending.Reservation,
	stream routing.Stream, out chan<- chat.Chunk,
) {
	defer close(out)
	served := outcome{
		status: http.StatusOK, provider: stream.Provider, model: stream.Model,
		attempts: stream.Attempts, streamed: true,
	}
	var reported *chat.Usage
	delivered := 0 // characters sent to the client
	for chunk := range stream.Chunks {
		if chunk.Usage != nil {
			reported = chunk.Usage
		}
		select {
		case out <- chunk:
			delivered += utf8.RuneCountInString(chunk.Delta)
		case <-ctx.Done(): // the client left: the router stops the upstream call
			served.status = statusClientClosed
			for range stream.Chunks {
				// drain until the router closes the stream
			}
		}
	}
	if reported != nil {
		served.usage = *reported
	} else { // a broken or abandoned stream: charge what was delivered
		served.usage = chat.Usage{
			PromptTokens:     budget.EstimatePromptTokens(call.Request.Messages),
			CompletionTokens: (delivered + 3) / 4, //nolint:mnd // about four characters a token
		}
		served.estimated = true
	}
	served.cost = s.cost(served.provider, served.model, served.usage)
	settleCtx := context.WithoutCancel(ctx) // settle even though the request is over
	reservation.Commit(settleCtx, served.cost)
	s.record(settleCtx, call, start, served)
}

// reserve holds the most the call can cost against the team's budget.
func (s *Service) reserve(ctx context.Context, call Call) (*spending.Reservation, error) {
	team := call.Caller.Team
	limit := budget.Micros(team.BudgetMicros)
	reservation, err := s.budget.Reserve(ctx, team.ID, limit, s.route.Estimate(call.Request))
	switch {
	case s.observer == nil:
	case err != nil:
		s.observer.BudgetRefused(ctx, team.Slug, err)
	case limit > 0:
		s.observer.BudgetUsed(ctx, team.Slug, reservation.MonthTotal(), limit)
	}
	return reservation, err
}

// cost is what usage cost on the entry that served it.
func (s *Service) cost(provider, model string, used chat.Usage) budget.Micros {
	price, _ := s.route.Price(provider, model)
	return price.Cost(used)
}

// outcome is how a call ended, for its usage event.
type outcome struct {
	status          int
	provider, model string
	attempts        []routing.Attempt
	usage           chat.Usage
	cost            budget.Micros
	estimated       bool
	streamed        bool
}

func (s *Service) record(ctx context.Context, call Call, start time.Time, result outcome) {
	now := s.now()
	event := usage.Event{
		ID: s.newID(), RequestID: call.RequestID, TeamID: call.Caller.Team.ID, KeyID: call.Caller.KeyID,
		Provider: result.provider, Model: result.model,
		PromptTokens: result.usage.PromptTokens, CompletionTokens: result.usage.CompletionTokens,
		ReasoningTokens: result.usage.ReasoningTokens, Cost: result.cost, UsageEstimated: result.estimated,
		Status: result.status, Latency: now.Sub(start), FallbackCount: max(0, len(result.attempts)-1),
		Streamed: result.streamed, OccurredAt: now,
	}
	s.usage.Publish(ctx, event)
	if s.observer != nil {
		s.observer.CallFinished(ctx, Finished{Team: call.Caller.Team.Slug, Event: event, Attempts: result.attempts})
	}
}

// statusOf is the HTTP status a failed route gives the client.
func statusOf(ctx context.Context, err error) int {
	if ctx.Err() != nil {
		return statusClientClosed
	}
	if _, exhausted := errors.AsType[*routing.ExhaustedError](err); exhausted {
		return http.StatusBadGateway
	}
	if _, rejected := errors.AsType[*provider.Error](err); rejected {
		return http.StatusBadGateway
	}
	return http.StatusInternalServerError
}

// attemptsOf is the attempts a failed route made, when it says; otherwise
// one attempt that failed with err.
func attemptsOf(err error) []routing.Attempt {
	if exhausted, ok := errors.AsType[*routing.ExhaustedError](err); ok {
		return exhausted.Attempts
	}
	return []routing.Attempt{{Err: err}}
}
