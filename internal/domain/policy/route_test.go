package policy_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
