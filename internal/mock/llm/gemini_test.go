package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

func TestGemini_GenerateContent(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	response, err := geminiClient(t, baseURL).Chat(t.Context(), ask("gemini-3.6-flash"))

	require.NoError(t, err)
	assert.Equal(t, testReply, response.Content)
	assert.Equal(t, "gemini-3.6-flash", response.Model)
	assert.Equal(t, chat.FinishStop, response.FinishReason)
	// prompt 12 chars and reply 19 chars, each ÷ 4 rounded up
	assert.Equal(t, chat.Usage{PromptTokens: 3, CompletionTokens: 5}, response.Usage)
}

const geminiStreamPath = "/v1beta/models/gemini-3.6-flash:streamGenerateContent?alt=sse"

func geminiBody() string {
	return `{"contents": [{"role": "user", "parts": [{"text": "abcdefgh"}]}]}`
}

func TestGemini_StreamGenerateContent(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	events, err := streamFrom(t, baseURL, geminiStreamPath, geminiBody())

	require.NoError(t, err)
	require.Len(t, events, 4, `"Hello from the mock" streams one word per event`)
	var text strings.Builder
	var last geminiResponse
	for _, event := range events {
		var chunk geminiResponse
		require.NoError(t, json.Unmarshal([]byte(event), &chunk))
		text.WriteString(chunk.Candidates[0].Content.Parts[0].Text)
		last = chunk
	}
	assert.Equal(t, testReply, text.String())
	assert.Equal(t, "STOP", last.Candidates[0].FinishReason, "only the last event finishes")
	assert.Equal(t, &geminiUsage{PromptTokenCount: 2, CandidatesTokenCount: 5, TotalTokenCount: 7}, last.UsageMetadata)
	assert.Equal(t, 1, requestCounts(t, baseURL).ByModel["gemini-3.6-flash"])
}
