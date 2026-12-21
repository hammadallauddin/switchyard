package mockllm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/integrations/gemini"
	"github.com/hammadallauddin/switchyard/internal/integrations/openaicompat"
)

const testReply = "Hello from the mock"

// startMock serves a mock with testReply and returns its URL.
func startMock(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(NewServer(Config{Reply: testReply}).Handler())
	t.Cleanup(server.Close)
	return server.URL
}

func geminiClient(t *testing.T, baseURL string) *gemini.Client {
	t.Helper()
	config := provider.Config{Name: "gemini-primary", Type: gemini.Type, BaseURL: baseURL, APIKey: "k"}
	client, err := gemini.New(config, &http.Client{})
	require.NoError(t, err)
	return client
}

func openAIClient(t *testing.T, baseURL string) *openaicompat.Client {
	t.Helper()
	config := provider.Config{Name: "local", Type: openaicompat.TypeCompatible, BaseURL: baseURL + "/v1"}
	client, err := openaicompat.New(config, &http.Client{})
	require.NoError(t, err)
	return client
}

// ask builds a request for model with one system and one user message.
func ask(model string) chat.Request {
	return chat.Request{Model: model, Messages: []chat.Message{
		{Role: chat.RoleSystem, Content: "abcd"},   // 4 chars
		{Role: chat.RoleUser, Content: "efghijkl"}, // 8 chars
	}}
}

// requestCounts reads GET /_mock/requests.
func requestCounts(t *testing.T, baseURL string) requestStats {
	t.Helper()
	response, err := http.Get(baseURL + "/_mock/requests")
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	require.Equal(t, http.StatusOK, response.StatusCode)
	var stats requestStats
	require.NoError(t, json.NewDecoder(response.Body).Decode(&stats))
	return stats
}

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

func TestRequests_CountsByModel(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	gem, local := geminiClient(t, baseURL), openAIClient(t, baseURL)

	for range 2 {
		_, err := gem.Chat(t.Context(), ask("gemini-3.6-flash"))
		require.NoError(t, err)
	}
	_, err := local.Chat(t.Context(), ask("llama3.2"))
	require.NoError(t, err)

	want := requestStats{Count: 3, ByModel: map[string]int{"gemini-3.6-flash": 2, "llama3.2": 1}}
	assert.Equal(t, want, requestCounts(t, baseURL))
}

func TestRequests_Reset(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	_, err := geminiClient(t, baseURL).Chat(t.Context(), ask("gemini-3.6-flash"))
	require.NoError(t, err)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, baseURL+"/_mock/requests", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()

	assert.Equal(t, http.StatusNoContent, response.StatusCode)
	assert.Equal(t, requestStats{Count: 0, ByModel: map[string]int{}}, requestCounts(t, baseURL))
}

func TestNewServer_DefaultReply(t *testing.T) {
	t.Parallel()
	assert.Equal(t, DefaultReply, NewServer(Config{}).config.Reply)
}

func TestHandler_RejectsBadRequests(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	tests := []struct {
		name, path, body string
		want             int
	}{
		{name: "gemini unknown method", path: "/v1beta/models/m:countTokens", body: `{}`, want: http.StatusNotFound},
		{name: "gemini bad json", path: "/v1beta/models/m:generateContent", body: `{`, want: http.StatusBadRequest},
		{name: "openai bad json", path: "/v1/chat/completions", body: `{`, want: http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+tc.path, strings.NewReader(tc.body))
			require.NoError(t, err)
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			assert.Equal(t, tc.want, response.StatusCode)
		})
	}
}

func TestWriteJSON_UnencodableBody(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	writeJSON(recorder, http.StatusOK, make(chan int))
	assert.Equal(t, http.StatusInternalServerError, recorder.Code)
}
