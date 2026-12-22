package usage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validEvent() Event {
	return Event{
		ID:        "0193f2a1-7c3e-7000-8000-0000000000e1",
		RequestID: "req-1", TeamID: "team-1", KeyID: "key-1", Provider: "gemini-primary", Model: "gemini-3.6-flash",
		PromptTokens: 10, CompletionTokens: 5, Cost: 3, Status: 200, Latency: time.Second,
		OccurredAt: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
	}
}

func TestEvent_Validate(t *testing.T) {
	t.Parallel()
	require.NoError(t, validEvent().Validate())

	bad := validEvent()
	bad.ID, bad.RequestID, bad.KeyID, bad.OccurredAt = "", "", "", time.Time{}
	bad.PromptTokens, bad.Cost = -1, -2
	err := bad.Validate()
	require.ErrorIs(t, err, ErrMissingField)
	require.ErrorIs(t, err, ErrNegativeAmount)
	for _, field := range []string{"event_id", "request_id", "key_id", "occurred_at", "prompt_tokens", "cost_micros"} {
		require.ErrorContains(t, err, field)
	}
	assert.NotContains(t, err.Error(), "team_id", "only the bad fields are reported")
}
