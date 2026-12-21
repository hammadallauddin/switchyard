package openaicompat

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
	"github.com/hammadallauddin/switchyard/internal/domain/chat"
	"github.com/hammadallauddin/switchyard/internal/platform"
)

const (
	testKey   = "sk-test"
	testModel = "gpt-5-mini"
)

// capturedRequest is what the fake server received.
type capturedRequest struct {
	path, authorization string
	body                map[string]any
}

const okResponse = `{
  "id": "chatcmpl-1",
  "object": "chat.completion",
  "model": "gpt-5-mini-2026-08-07",
  "choices": [{"index": 0, "message": {"role": "assistant", "content": "Hello!"}, "finish_reason": "length"}],
  "usage": {
    "prompt_tokens": 11, "completion_tokens": 40, "total_tokens": 51,
    "completion_tokens_details": {"reasoning_tokens": 25}
  }
}`

// fakeServer starts a server that records each request and replies 200 with
// okResponse, and returns a client of the given type for it.
func fakeServer(t *testing.T, providerType string, apiKey platform.Secret) (*Client, <-chan capturedRequest) {
	t.Helper()
	captured := make(chan capturedRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var decoded map[string]any
		assert.NoError(t, json.Unmarshal(raw, &decoded))
		captured <- capturedRequest{path: r.URL.Path, authorization: r.Header.Get("Authorization"), body: decoded}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, okResponse)
	}))
	t.Cleanup(server.Close)
	config := provider.Config{Name: "test", Type: providerType, BaseURL: server.URL + "/v1", APIKey: apiKey}
	client, err := New(config, &http.Client{})
	require.NoError(t, err)
	return client, captured
}

// sortedKeys lists the top-level fields of a decoded JSON body.
func sortedKeys(body map[string]any) []string { return slices.Sorted(maps.Keys(body)) }

// sayHi is the smallest valid request.
func sayHi() chat.Request {
	return chat.Request{Model: testModel, Messages: []chat.Message{{Role: chat.RoleUser, Content: "hi"}}}
}

func TestNew_OpenAIRequiresKey(t *testing.T) {
	t.Parallel()
	_, err := New(provider.Config{Name: "openai", Type: TypeOpenAI}, &http.Client{})
	require.ErrorIs(t, err, ErrMissingAPIKey)
}

func TestNew_OpenAIDefaultsBaseURL(t *testing.T) {
	t.Parallel()
	client, err := New(provider.Config{Name: "openai", Type: TypeOpenAI, APIKey: testKey}, &http.Client{})
	require.NoError(t, err)
	assert.Equal(t, DefaultOpenAIBaseURL, client.baseURL)
	assert.Equal(t, "openai", client.Name())
}

func TestNew_CompatibleRequiresBaseURL(t *testing.T) {
	t.Parallel()
	_, err := New(provider.Config{Name: "ollama-local", Type: TypeCompatible}, &http.Client{})
	require.ErrorIs(t, err, ErrMissingBaseURL)
}

func TestNew_RejectsOtherTypes(t *testing.T) {
	t.Parallel()
	_, err := New(provider.Config{Name: "x", Type: "gemini", APIKey: testKey}, &http.Client{})
	require.ErrorIs(t, err, provider.ErrUnknownType)
}

func TestRegister_BuildsBothTypes(t *testing.T) {
	t.Parallel()
	factory := provider.NewFactory()
	Register(factory)

	openai, err := factory.Build(provider.Config{Name: "openai", Type: TypeOpenAI, APIKey: testKey}, &http.Client{})
	require.NoError(t, err)
	assert.IsType(t, &Client{}, openai)

	ollama := provider.Config{Name: "ollama-local", Type: TypeCompatible, BaseURL: "http://ollama:11434/v1"}
	local, err := factory.Build(ollama, &http.Client{})
	require.NoError(t, err)
	assert.IsType(t, &Client{}, local)

	_, err = factory.Build(provider.Config{Name: "broken", Type: TypeCompatible}, &http.Client{})
	require.ErrorIs(t, err, ErrMissingBaseURL)
}

func TestChat_SendsBearerWhenKeySet(t *testing.T) {
	t.Parallel()
	client, captured := fakeServer(t, TypeCompatible, testKey)

	_, err := client.Chat(t.Context(), sayHi())

	require.NoError(t, err)
	got := <-captured
	assert.Equal(t, "/v1/chat/completions", got.path)
	assert.Equal(t, "Bearer "+testKey, got.authorization)
}

func TestChat_NoAuthHeaderWithoutKey(t *testing.T) {
	t.Parallel()
	client, captured := fakeServer(t, TypeCompatible, "")

	_, err := client.Chat(t.Context(), sayHi())

	require.NoError(t, err)
	assert.Empty(t, (<-captured).authorization)
}

func TestChat_OpenAITranslatesRequest(t *testing.T) {
	t.Parallel()
	client, captured := fakeServer(t, TypeOpenAI, testKey)
	temperature, topP := 0.4, 0.9

	_, err := client.Chat(t.Context(), chat.Request{
		Model: testModel,
		Messages: []chat.Message{
			{Role: chat.RoleSystem, Content: "be brief"},
			{Role: chat.RoleUser, Content: "hi"},
			{Role: chat.RoleAssistant, Content: "hello"},
		},
		MaxTokens: 128, Temperature: &temperature, TopP: &topP, Stop: []string{"END"}, Reasoning: chat.ReasoningLow,
	})

	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"model": testModel,
		"messages": []any{
			map[string]any{"role": "system", "content": "be brief"},
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "assistant", "content": "hello"},
		},
		"max_completion_tokens": 128.0,
		"temperature":           0.4,
		"top_p":                 0.9,
		"stop":                  []any{"END"},
		"reasoning_effort":      "low",
	}, (<-captured).body)
}

func TestChat_CompatibleSendsMaxTokensWithoutReasoningEffort(t *testing.T) {
	t.Parallel()
	client, captured := fakeServer(t, TypeCompatible, "")
	request := sayHi()
	request.MaxTokens, request.Reasoning = 128, chat.ReasoningHigh

	_, err := client.Chat(t.Context(), request)

	require.NoError(t, err)
	got := (<-captured).body
	assert.InDelta(t, 128.0, got["max_tokens"], 0)
	assert.NotContains(t, got, "max_completion_tokens")
	assert.NotContains(t, got, "reasoning_effort", "most OpenAI-compatible servers reject unknown fields")
}

func TestChat_OmitsUnsetOptions(t *testing.T) {
	t.Parallel()
	client, captured := fakeServer(t, TypeOpenAI, testKey)

	_, err := client.Chat(t.Context(), sayHi())

	require.NoError(t, err)
	assert.Equal(t, []string{"messages", "model"}, sortedKeys((<-captured).body))
}

func TestChat_MapsUsageAndFinish(t *testing.T) {
	t.Parallel()
	client, _ := fakeServer(t, TypeOpenAI, testKey)

	response, err := client.Chat(t.Context(), sayHi())

	require.NoError(t, err)
	assert.Equal(t, chat.Response{
		ID:           "chatcmpl-1",
		Model:        "gpt-5-mini-2026-08-07",
		Content:      "Hello!",
		FinishReason: chat.FinishLength,
		Usage:        chat.Usage{PromptTokens: 11, CompletionTokens: 40, ReasoningTokens: 25},
	}, response)
}

func TestMapFinishReason(t *testing.T) {
	t.Parallel()
	tests := map[string]chat.FinishReason{
		"stop":           chat.FinishStop,
		"length":         chat.FinishLength,
		"content_filter": chat.FinishContentFilter,
		"tool_calls":     chat.FinishStop,
		"":               chat.FinishStop,
	}
	for reason, want := range tests {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, want, mapFinishReason(reason))
		})
	}
}

func TestFromWire_NoChoices(t *testing.T) {
	t.Parallel()
	response := fromWire(chatResponse{ID: "x"}, testModel)
	assert.Equal(t, chat.Response{ID: "x", Model: testModel, FinishReason: chat.FinishStop}, response)
}

func TestStream_NotSupportedYet(t *testing.T) {
	t.Parallel()
	client, _ := fakeServer(t, TypeOpenAI, testKey)
	_, err := client.Stream(t.Context(), sayHi())
	require.ErrorIs(t, err, provider.ErrStreamingUnsupported)
}

// replyWith starts a server that answers every request with status, the
// given headers and body, and returns an openai client for it.
func replyWith(t *testing.T, status int, headers map[string]string, body string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return clientFor(t, server.URL, 0)
}

// clientFor returns an openai client for the server at baseURL.
func clientFor(t *testing.T, baseURL string, timeout time.Duration) *Client {
	t.Helper()
	config := provider.Config{Name: "openai", Type: TypeOpenAI, BaseURL: baseURL, APIKey: testKey, Timeout: timeout}
	client, err := New(config, &http.Client{})
	require.NoError(t, err)
	return client
}

// requireProviderError asserts err is a *provider.Error and returns it.
func requireProviderError(t *testing.T, err error) *provider.Error {
	t.Helper()
	var providerErr *provider.Error
	require.ErrorAs(t, err, &providerErr)
	assert.Equal(t, "openai", providerErr.Provider)
	return providerErr
}

// hangingServer never answers until the request is cancelled.
func hangingServer(t *testing.T) string {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })
	return server.URL
}

func TestChat_503Retryable(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusServiceUnavailable, map[string]string{"Retry-After": "7"},
		`{"error": {"message": "The server is overloaded", "type": "server_error", "code": null}}`)

	_, err := client.Chat(t.Context(), sayHi())

	providerErr := requireProviderError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, providerErr.Status)
	assert.True(t, providerErr.Retryable)
	assert.Equal(t, 7*time.Second, providerErr.RetryAfter)
	require.ErrorContains(t, err, "server_error: The server is overloaded")
}

func TestChat_401NotRetryable(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusUnauthorized, nil,
		`{"error": {"message": "Incorrect API key provided", "type": "invalid_request_error", "code": "invalid_api_key"}}`)

	_, err := client.Chat(t.Context(), sayHi())

	providerErr := requireProviderError(t, err)
	assert.Equal(t, http.StatusUnauthorized, providerErr.Status)
	assert.False(t, providerErr.Retryable)
	require.ErrorContains(t, err, "Incorrect API key provided")
}

func TestChat_ErrorWithoutJSONBody(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusBadGateway, nil, "<html>bad gateway</html>")

	_, err := client.Chat(t.Context(), sayHi())

	providerErr := requireProviderError(t, err)
	assert.True(t, providerErr.Retryable)
	assert.EqualError(t, providerErr.Err, "openai api error: Bad Gateway")
}

func TestChat_MalformedSuccessBodyNotRetryable(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusOK, nil, `{"choices": "not a list"}`)

	_, err := client.Chat(t.Context(), sayHi())

	assert.False(t, requireProviderError(t, err).Retryable)
}

func TestChat_ContextCanceled(t *testing.T) {
	t.Parallel()
	client := clientFor(t, hangingServer(t), 0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := client.Chat(ctx, sayHi())

	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, requireProviderError(t, err).Retryable)
}

func TestChat_TimeoutRetryable(t *testing.T) {
	t.Parallel()
	client := clientFor(t, hangingServer(t), time.Millisecond)

	_, err := client.Chat(t.Context(), sayHi())

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, requireProviderError(t, err).Retryable)
}

func TestChat_ConnectionRefusedRetryable(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.NotFoundHandler())
	baseURL := server.URL
	server.Close() // nothing listens there any more

	_, err := clientFor(t, baseURL, 0).Chat(t.Context(), sayHi())

	assert.True(t, requireProviderError(t, err).Retryable)
}

func TestChat_UnencodableRequestNotRetryable(t *testing.T) {
	t.Parallel()
	request := sayHi()
	notANumber := math.NaN()
	request.Temperature = &notANumber

	_, err := clientFor(t, "http://unused", 0).Chat(t.Context(), request)

	assert.False(t, requireProviderError(t, err).Retryable)
	require.ErrorContains(t, err, "encode request")
}

func TestChat_InvalidBaseURLNotRetryable(t *testing.T) {
	t.Parallel()
	_, err := clientFor(t, "http://bad host", 0).Chat(t.Context(), sayHi())

	assert.False(t, requireProviderError(t, err).Retryable)
	require.ErrorContains(t, err, "build request")
}
