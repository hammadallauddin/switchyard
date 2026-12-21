package gemini

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
)

const (
	testKey   = "test-key"
	testModel = "gemini-3.6-flash"
)

// capturedRequest is what the fake Gemini server received.
type capturedRequest struct {
	method, path, apiKey, contentType string
	body                              map[string]any
}

// fakeGemini starts a server that records each request and replies 200 with
// body.
func fakeGemini(t *testing.T, body string) (*Client, <-chan capturedRequest) {
	t.Helper()
	captured := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var decoded map[string]any
		assert.NoError(t, json.Unmarshal(raw, &decoded))
		captured <- capturedRequest{
			method: r.Method, path: r.URL.Path, apiKey: r.Header.Get(apiKeyHeader),
			contentType: r.Header.Get("Content-Type"), body: decoded,
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	config := provider.Config{Name: "gemini-primary", Type: Type, BaseURL: server.URL, APIKey: testKey}
	client, err := New(config, server.Client())
	require.NoError(t, err)
	return client, captured
}

// sayHi is the smallest valid request.
func sayHi() chat.Request {
	return chat.Request{Model: testModel, Messages: []chat.Message{{Role: chat.RoleUser, Content: "hi"}}}
}

const okResponse = `{
  "responseId": "resp-1",
  "modelVersion": "gemini-3.6-flash-001",
  "candidates": [{
    "content": {"role": "model", "parts": [
      {"text": "planning the answer", "thought": true},
      {"text": "Hello"},
      {"text": ", world"}
    ]},
    "finishReason": "STOP"
  }],
  "usageMetadata": {"promptTokenCount": 12, "candidatesTokenCount": 30, "thoughtsTokenCount": 70}
}`

func TestNew_RequiresAPIKey(t *testing.T) {
	t.Parallel()
	_, err := New(provider.Config{Name: "gemini-primary", Type: Type}, http.DefaultClient)
	require.ErrorIs(t, err, ErrMissingAPIKey)
}

func TestNew_DefaultsBaseURL(t *testing.T) {
	t.Parallel()
	client, err := New(provider.Config{Name: "gemini-primary", Type: Type, APIKey: testKey}, http.DefaultClient)
	require.NoError(t, err)
	assert.Equal(t, DefaultBaseURL, client.baseURL)
	assert.Equal(t, "gemini-primary", client.Name())
}

func TestRegister_BuildsThroughTheFactory(t *testing.T) {
	t.Parallel()
	factory := provider.NewFactory()
	Register(factory)

	built, err := factory.Build(provider.Config{Name: "gemini-primary", Type: Type, APIKey: testKey}, http.DefaultClient)
	require.NoError(t, err)
	assert.IsType(t, &Client{}, built)

	_, err = factory.Build(provider.Config{Name: "no-key", Type: Type}, http.DefaultClient)
	require.ErrorIs(t, err, ErrMissingAPIKey)
}

func TestChat_TranslatesRequest(t *testing.T) {
	t.Parallel()
	client, captured := fakeGemini(t, okResponse)
	temperature, topP := 0.3, 0.8

	_, err := client.Chat(t.Context(), chat.Request{
		Model: testModel,
		Messages: []chat.Message{
			{Role: chat.RoleSystem, Content: "be brief"},
			{Role: chat.RoleUser, Content: "hi"},
			{Role: chat.RoleAssistant, Content: "hello"},
			{Role: chat.RoleUser, Content: "how are you?"},
		},
		MaxTokens: 256, Temperature: &temperature, TopP: &topP, Stop: []string{"END"},
	})
	require.NoError(t, err)

	got := <-captured
	assert.Equal(t, http.MethodPost, got.method)
	assert.Equal(t, "/v1beta/models/"+testModel+":generateContent", got.path)
	assert.Equal(t, testKey, got.apiKey)
	assert.Equal(t, "application/json", got.contentType)
	assert.Equal(t, map[string]any{"parts": []any{map[string]any{"text": "be brief"}}}, got.body["systemInstruction"])
	assert.Equal(t, []any{
		map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}},
		map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hello"}}},
		map[string]any{"role": "user", "parts": []any{map[string]any{"text": "how are you?"}}},
	}, got.body["contents"])
	assert.Equal(t, map[string]any{
		"maxOutputTokens": 256.0, "temperature": 0.3, "topP": 0.8, "stopSequences": []any{"END"},
	}, got.body["generationConfig"])
}

func TestChat_OmitsUnsetOptions(t *testing.T) {
	t.Parallel()
	client, captured := fakeGemini(t, okResponse)

	_, err := client.Chat(t.Context(), sayHi())
	require.NoError(t, err)

	got := <-captured
	assert.NotContains(t, got.body, "systemInstruction")
	assert.NotContains(t, got.body, "generationConfig")
}

func TestChat_SendsThinkingLevel(t *testing.T) {
	t.Parallel()
	client, captured := fakeGemini(t, okResponse)

	request := sayHi()
	request.Reasoning = chat.ReasoningMinimal
	_, err := client.Chat(t.Context(), request)
	require.NoError(t, err)

	got := <-captured
	want := map[string]any{"thinkingConfig": map[string]any{"thinkingLevel": "MINIMAL"}}
	assert.Equal(t, want, got.body["generationConfig"])
}

func TestChat_MapsResponse(t *testing.T) {
	t.Parallel()
	client, _ := fakeGemini(t, okResponse)

	response, err := client.Chat(t.Context(), sayHi())

	require.NoError(t, err)
	assert.Equal(t, "resp-1", response.ID)
	assert.Equal(t, "gemini-3.6-flash-001", response.Model)
	assert.Equal(t, "Hello, world", response.Content, "thought parts are not part of the answer")
	assert.Equal(t, chat.FinishStop, response.FinishReason)
}

func TestChat_CountsThinkingTokensAsOutput(t *testing.T) {
	t.Parallel()
	client, _ := fakeGemini(t, okResponse)

	response, err := client.Chat(t.Context(), sayHi())

	require.NoError(t, err)
	assert.Equal(t, chat.Usage{PromptTokens: 12, CompletionTokens: 100, ReasoningTokens: 70}, response.Usage)
}

func TestChat_PromptBlocked(t *testing.T) {
	t.Parallel()
	client, _ := fakeGemini(t, `{
	  "promptFeedback": {"blockReason": "SAFETY"},
	  "usageMetadata": {"promptTokenCount": 9, "totalTokenCount": 9}
	}`)

	response, err := client.Chat(t.Context(), sayHi())

	require.NoError(t, err, "a blocked prompt is an answer, not a failure: no fallback")
	assert.Equal(t, chat.FinishContentFilter, response.FinishReason)
	assert.Empty(t, response.Content)
	assert.Equal(t, 9, response.Usage.PromptTokens)
	assert.Equal(t, testModel, response.Model, "falls back to the requested model when Gemini names none")
}

func TestMapFinishReason(t *testing.T) {
	t.Parallel()
	tests := map[string]chat.FinishReason{
		"STOP":               chat.FinishStop,
		"MAX_TOKENS":         chat.FinishLength,
		"SAFETY":             chat.FinishContentFilter,
		"RECITATION":         chat.FinishContentFilter,
		"BLOCKLIST":          chat.FinishContentFilter,
		"PROHIBITED_CONTENT": chat.FinishContentFilter,
		"SPII":               chat.FinishContentFilter,
		"OTHER":              chat.FinishStop,
		"":                   chat.FinishStop,
	}
	for reason, want := range tests {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, want, mapFinishReason(reason))
		})
	}
}

func TestStream_NotSupportedYet(t *testing.T) {
	t.Parallel()
	client, _ := fakeGemini(t, okResponse)
	_, err := client.Stream(context.Background(), chat.Request{})
	require.ErrorIs(t, err, provider.ErrStreamingUnsupported)
}
