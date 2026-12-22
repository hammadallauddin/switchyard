package budget

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

func TestCost_ComputesFromPrices(t *testing.T) {
	t.Parallel()
	price := Price{InputPer1M: 3 * MicrosPerUSD, OutputPer1M: 15 * MicrosPerUSD}
	assert.Equal(t, Micros(18_000_000), price.Cost(chat.Usage{PromptTokens: 1_000_000, CompletionTokens: 1_000_000}))
	assert.Equal(t, Micros(0), price.Cost(chat.Usage{}))
}

func TestCost_RoundsUp(t *testing.T) {
	t.Parallel()
	price := Price{InputPer1M: 100_000, OutputPer1M: 400_000} // $0.10 and $0.40
	// 3 * 0.1 + 2 * 0.4 = 1.1 micro-dollars: charged 2.
	assert.Equal(t, Micros(2), price.Cost(chat.Usage{PromptTokens: 3, CompletionTokens: 2}))
	assert.Equal(t, Micros(1), price.Cost(chat.Usage{PromptTokens: 1}), "any use costs at least 1")
}

func TestEstimate_AssumesEveryOutputToken(t *testing.T) {
	t.Parallel()
	price := Price{InputPer1M: MicrosPerUSD, OutputPer1M: 2 * MicrosPerUSD}
	assert.Equal(t, Micros(5000), price.Estimate(1000, 2000))
}

func TestEstimatePromptTokens(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 0, EstimatePromptTokens(nil))
	assert.Equal(t, 8+1, EstimatePromptTokens([]chat.Message{{Content: "hi"}}), "rounded up, plus framing")
	assert.Equal(t, 8+3+8+0, EstimatePromptTokens([]chat.Message{{Content: "be brief now"}, {Content: ""}}))
	assert.Equal(t, 8+1, EstimatePromptTokens([]chat.Message{{Content: "héé"}}), "characters, not bytes")
}

func TestCapMaxTokens(t *testing.T) {
	t.Parallel()
	tests := map[string]struct{ requested, limit, want int }{
		"under the cap": {requested: 100, limit: 2048, want: 100},
		"over the cap":  {requested: 10_000, limit: 2048, want: 2048},
		"at the cap":    {requested: 2048, limit: 2048, want: 2048},
		"not asked":     {requested: 0, limit: 2048, want: 2048},
		"negative":      {requested: -1, limit: 2048, want: 2048},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, CapMaxTokens(tc.requested, tc.limit))
		})
	}
}

func TestMicros_USD(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "0.000150", Micros(150).USD())
	assert.Equal(t, "300.000000", Micros(300_000_000).USD())
	assert.Equal(t, "-1.500000", Micros(-1_500_000).USD())
}
