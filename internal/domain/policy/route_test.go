package policy_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/budget"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/domain/policy"
)

func validRoute() policy.Route {
	return policy.Route{
		Alias:          "support-default",
		AttemptTimeout: 20 * time.Second,
		Entries: []policy.Entry{
			{Provider: "gemini-primary", Model: "gemini-3.6-flash", MaxOutputTokens: 2048, Reasoning: chat.ReasoningLow},
			{Provider: "gemini-secondary", Model: "gemini-3.6-flash", MaxOutputTokens: 2048},
		},
	}
}

func TestRoute_Validate(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change  func(*policy.Route)
		wantErr error
		field   string
	}{
		"valid":    {change: func(*policy.Route) {}},
		"no alias": {change: func(r *policy.Route) { r.Alias = "" }, wantErr: policy.ErrMissingAlias, field: "alias"},
		"zero timeout": {
			change: func(r *policy.Route) { r.AttemptTimeout = 0 }, wantErr: policy.ErrInvalidTimeout,
			field: "attempt_timeout",
		},
		"negative timeout": {
			change: func(r *policy.Route) { r.AttemptTimeout = -time.Second }, wantErr: policy.ErrInvalidTimeout,
		},
		"empty chain": {change: func(r *policy.Route) { r.Entries = nil }, wantErr: policy.ErrEmptyChain, field: "entries"},
		"negative price": {
			change: func(r *policy.Route) { r.Entries[0].Price.OutputPer1M = -1 }, wantErr: policy.ErrNegativePrice,
			field: "entries[0]: price",
		},
		"no provider": {
			change: func(r *policy.Route) { r.Entries[1].Provider = "" }, wantErr: policy.ErrMissingProvider,
			field: "entries[1]: provider",
		},
		"no model": {
			change: func(r *policy.Route) { r.Entries[0].Model = "" }, wantErr: policy.ErrMissingModel,
			field: "entries[0]: model",
		},
		"bad reasoning": {
			change: func(r *policy.Route) { r.Entries[1].Reasoning = "lots" }, wantErr: chat.ErrInvalidReasoning,
			field: "entries[1]: reasoning",
		},
		"zero max output": {
			change: func(r *policy.Route) { r.Entries[0].MaxOutputTokens = 0 }, wantErr: policy.ErrInvalidMaxOutputTokens,
			field: "entries[0]: max_output_tokens",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			route := validRoute()
			tc.change(&route)
			err := route.Validate()
			if tc.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.wantErr)
			assert.Contains(t, err.Error(), tc.field)
		})
	}
}

func TestRoute_ValidateReportsEveryProblem(t *testing.T) {
	t.Parallel()
	err := policy.Route{Entries: []policy.Entry{{}}}.Validate()
	for _, want := range []error{
		policy.ErrMissingAlias, policy.ErrInvalidTimeout, policy.ErrMissingProvider,
		policy.ErrMissingModel, policy.ErrInvalidMaxOutputTokens,
	} {
		assert.ErrorIs(t, err, want)
	}
}

func TestRoute_PriceOfTheServingEntry(t *testing.T) {
	t.Parallel()
	route := validRoute()
	route.Entries[1].Price = budget.Price{InputPer1M: 1, OutputPer1M: 2}
	price, ok := route.Price("gemini-secondary", "gemini-3.6-flash")
	require.True(t, ok)
	assert.Equal(t, budget.Price{InputPer1M: 1, OutputPer1M: 2}, price)
	_, ok = route.Price("ghost", "gemini-3.6-flash")
	assert.False(t, ok)
}

func TestRoute_EstimateIsTheCostliestEntry(t *testing.T) {
	t.Parallel()
	route := validRoute()
	route.Entries[0].Price = budget.Price{InputPer1M: budget.MicrosPerUSD, OutputPer1M: budget.MicrosPerUSD}
	route.Entries[0].MaxOutputTokens = 1000
	route.Entries[1].Price = budget.Price{InputPer1M: budget.MicrosPerUSD, OutputPer1M: 4 * budget.MicrosPerUSD}
	route.Entries[1].MaxOutputTokens = 500
	request := chat.Request{Messages: []chat.Message{{Role: chat.RoleUser, Content: "12345678"}}} // 2 + 8 tokens

	// entry 0: 10 + 1000 = 1010 micros; entry 1: 10 + 500*4 = 2010 micros
	assert.Equal(t, budget.Micros(2010), route.Estimate(request))
	request.MaxTokens = 100 // the client's smaller limit counts too
	assert.Equal(t, budget.Micros(410), route.Estimate(request))
}
