package gemini

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
	return newTestClient(t, server.URL, 0), captured
}

// newTestClient returns a client for the Gemini API at baseURL.
func newTestClient(t *testing.T, baseURL string, timeout time.Duration) *Client {
	t.Helper()
	config := provider.Config{Name: "gemini-primary", Type: Type, BaseURL: baseURL, APIKey: testKey, Timeout: timeout}
	client, err := New(config, &http.Client{})
	require.NoError(t, err)
	return client
}

// replyWith starts a server that answers every request with status, the
// given headers and body, and returns a client for it.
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
	return newTestClient(t, server.URL, 0)
}

// requireProviderError asserts err is a *provider.Error and returns it.
func requireProviderError(t *testing.T, err error) *provider.Error {
	t.Helper()
	var providerErr *provider.Error
	require.ErrorAs(t, err, &providerErr)
	assert.Equal(t, "gemini-primary", providerErr.Provider)
	return providerErr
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

const quotaExceeded = `{"error": {
  "code": 429,
  "message": "Resource has been exhausted (e.g. check quota).",
  "status": "RESOURCE_EXHAUSTED",
  "details": [
    {"@type": "type.googleapis.com/google.rpc.QuotaFailure", "violations": []},
    {"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "17s"}
  ]
}}`

func TestChat_429Retryable(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusTooManyRequests, nil, quotaExceeded)

	_, err := client.Chat(t.Context(), sayHi())

	providerErr := requireProviderError(t, err)
	assert.Equal(t, http.StatusTooManyRequests, providerErr.Status)
	assert.True(t, providerErr.Retryable)
	require.ErrorContains(t, err, "RESOURCE_EXHAUSTED")
	require.ErrorContains(t, err, "Resource has been exhausted")
}

func TestChat_429ParsesRetryDelay(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusTooManyRequests, nil, quotaExceeded)

	_, err := client.Chat(t.Context(), sayHi())

	assert.Equal(t, 17*time.Second, requireProviderError(t, err).RetryAfter)
}

func TestChat_429FallsBackToRetryAfterHeader(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusTooManyRequests, map[string]string{"Retry-After": "5"}, `{"error": {"code": 429}}`)

	_, err := client.Chat(t.Context(), sayHi())

	assert.Equal(t, 5*time.Second, requireProviderError(t, err).RetryAfter)
}

func TestChat_400NotRetryable(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusBadRequest, nil,
		`{"error": {"code": 400, "message": "Invalid value at 'contents'", "status": "INVALID_ARGUMENT"}}`)

	_, err := client.Chat(t.Context(), sayHi())

	providerErr := requireProviderError(t, err)
	assert.Equal(t, http.StatusBadRequest, providerErr.Status)
	assert.False(t, providerErr.Retryable)
	require.ErrorContains(t, err, "INVALID_ARGUMENT")
}

func TestChat_ErrorWithoutJSONBody(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusBadGateway, nil, "<html>bad gateway</html>")

	_, err := client.Chat(t.Context(), sayHi())

	providerErr := requireProviderError(t, err)
	assert.True(t, providerErr.Retryable)
	assert.EqualError(t, providerErr.Err, "gemini api error: Bad Gateway", "falls back to the HTTP status text")
}

func TestChat_MalformedSuccessBodyNotRetryable(t *testing.T) {
	t.Parallel()
	client := replyWith(t, http.StatusOK, nil, `{"candidates": "not a list"}`)

	_, err := client.Chat(t.Context(), sayHi())

	assert.False(t, requireProviderError(t, err).Retryable)
}

func TestChat_ContextCanceled(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })
	client := newTestClient(t, server.URL, 0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := client.Chat(ctx, sayHi())

	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, requireProviderError(t, err).Retryable, "the caller has gone; nobody to retry for")
}

func TestChat_TimeoutRetryable(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })
	client := newTestClient(t, server.URL, time.Millisecond)

	_, err := client.Chat(t.Context(), sayHi())

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, requireProviderError(t, err).Retryable)
}

func TestChat_ConnectionRefusedRetryable(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.NotFoundHandler())
	baseURL := server.URL
	server.Close() // nothing listens there any more

	_, err := newTestClient(t, baseURL, 0).Chat(t.Context(), sayHi())

	assert.True(t, requireProviderError(t, err).Retryable)
}

func TestChat_UnencodableRequestNotRetryable(t *testing.T) {
	t.Parallel()
	client, _ := fakeGemini(t, okResponse)
	request := sayHi()
	notANumber := math.NaN()
	request.Temperature = &notANumber

	_, err := client.Chat(t.Context(), request)

	assert.False(t, requireProviderError(t, err).Retryable)
	require.ErrorContains(t, err, "encode request")
}

func TestChat_InvalidBaseURLNotRetryable(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, "http://bad host", 0)

	_, err := client.Chat(t.Context(), sayHi())

	assert.False(t, requireProviderError(t, err).Retryable)
	require.ErrorContains(t, err, "build request")
}
