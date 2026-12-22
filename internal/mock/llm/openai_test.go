package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

func TestOpenAI_ChatCompletions(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	response, err := openAIClient(t, baseURL).Chat(t.Context(), ask("llama3.2"))

	require.NoError(t, err)
	assert.Equal(t, testReply, response.Content)
	assert.Equal(t, "llama3.2", response.Model)
	assert.Equal(t, chat.FinishStop, response.FinishReason)
	assert.Equal(t, chat.Usage{PromptTokens: 3, CompletionTokens: 5}, response.Usage)
	assert.NotEmpty(t, response.ID)
}

func openAIBody(includeUsage bool) string {
	usage := ""
	if includeUsage {
		usage = `, "stream_options": {"include_usage": true}`
	}
	return `{"model": "llama3.2", "stream": true, "messages": [{"role": "user", "content": "abcdefgh"}]` + usage + `}`
}

func TestOpenAI_StreamChatCompletions(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	events, err := streamFrom(t, baseURL, "/v1/chat/completions", openAIBody(true))

	require.NoError(t, err)
	require.Len(t, events, 7, "4 content chunks, a finish chunk, a usage chunk and [DONE]")
	assert.Equal(t, doneMarker, events[6])
	var text strings.Builder
	for _, event := range events[:4] {
		var chunk openAIChunk
		require.NoError(t, json.Unmarshal([]byte(event), &chunk))
		assert.Equal(t, "chat.completion.chunk", chunk.Object)
		assert.Nil(t, chunk.Choices[0].FinishReason)
		text.WriteString(chunk.Choices[0].Delta.Content)
	}
	assert.Equal(t, testReply, text.String())

	var finish, usage openAIChunk
	require.NoError(t, json.Unmarshal([]byte(events[4]), &finish))
	require.NoError(t, json.Unmarshal([]byte(events[5]), &usage))
	require.NotNil(t, finish.Choices[0].FinishReason)
	assert.Equal(t, "stop", *finish.Choices[0].FinishReason)
	assert.Empty(t, usage.Choices)
	assert.Equal(t, &openAIUsage{PromptTokens: 2, CompletionTokens: 5, TotalTokens: 7}, usage.Usage)
}

func TestOpenAI_StreamWithoutUsage(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)

	events, err := streamFrom(t, baseURL, "/v1/chat/completions", openAIBody(false))

	require.NoError(t, err)
	require.Len(t, events, 6, "no usage chunk unless stream_options.include_usage is set")
	assert.Equal(t, doneMarker, events[5])
}
