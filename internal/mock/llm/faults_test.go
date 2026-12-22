package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/app/provider"
)

// control sends a /_mock control request and returns the status.
func control(t *testing.T, method, url string, body any) int {
	t.Helper()
	var payload bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&payload).Encode(body))
	}
	request, err := http.NewRequestWithContext(t.Context(), method, url, &payload)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()
	return response.StatusCode
}

func addFault(t *testing.T, baseURL string, fault Fault) {
	t.Helper()
	require.Equal(t, http.StatusNoContent, control(t, http.MethodPost, baseURL+"/_mock/faults", fault))
}

func TestFault_StatusForNTimes(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Match: "gemini-3.6-flash", Status: http.StatusTooManyRequests, Times: 2})
	client := geminiClient(t, baseURL)

	for range 2 {
		_, err := client.Chat(t.Context(), ask("gemini-3.6-flash"))
		var providerErr *provider.Error
		require.ErrorAs(t, err, &providerErr)
		assert.Equal(t, http.StatusTooManyRequests, providerErr.Status)
		assert.True(t, providerErr.Retryable)
		assert.Equal(t, time.Second, providerErr.RetryAfter, "a 429 carries a one-second RetryInfo")
	}
	response, err := client.Chat(t.Context(), ask("gemini-3.6-flash"))
	require.NoError(t, err, "the fault is used up after two requests")
	assert.Equal(t, testReply, response.Content)
	assert.Equal(t, 3, requestCounts(t, baseURL).Count, "failed requests are counted too")
}

func TestFault_MatchesOnlyItsModel(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Match: "gemini-3.6-flash", Status: http.StatusServiceUnavailable})

	_, err := geminiClient(t, baseURL).Chat(t.Context(), ask("gemini-3.5-flash-lite"))
	require.NoError(t, err)
	_, err = geminiClient(t, baseURL).Chat(t.Context(), ask("gemini-3.6-flash"))
	require.Error(t, err)
}

func TestFault_EmptyMatchHitsEveryModelForever(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Status: http.StatusInternalServerError})

	for _, model := range []string{"a", "b", "a"} {
		_, err := openAIClient(t, baseURL).Chat(t.Context(), ask(model))
		var providerErr *provider.Error
		require.ErrorAs(t, err, &providerErr)
		assert.Equal(t, http.StatusInternalServerError, providerErr.Status)
		require.ErrorContains(t, err, "mock fault")
	}
}

func TestFault_Delay(t *testing.T) {
	t.Parallel()
	const delay = 80 * time.Millisecond
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Match: "slow", DelayMS: int(delay / time.Millisecond), Times: 1})

	started := time.Now()
	response, err := openAIClient(t, baseURL).Chat(t.Context(), ask("slow"))

	require.NoError(t, err, "a delay-only fault still answers")
	assert.Equal(t, testReply, response.Content)
	assert.GreaterOrEqual(t, time.Since(started), delay)
}

func TestFault_ClearRemovesFaults(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Status: http.StatusInternalServerError})

	require.Equal(t, http.StatusNoContent, control(t, http.MethodDelete, baseURL+"/_mock/faults", nil))

	_, err := geminiClient(t, baseURL).Chat(t.Context(), ask("gemini-3.6-flash"))
	require.NoError(t, err)
}

func TestFault_RejectsInvalidFaults(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	tests := map[string]any{
		"not json":        "{",
		"status too low":  Fault{Status: 200},
		"negative times":  Fault{Status: 500, Times: -1},
		"negative delay":  Fault{DelayMS: -1},
		"does nothing":    Fault{Match: "m"},
		"negative cut":    Fault{CutAfterChunks: -2},
		"unknown field":   map[string]any{"statsu": 500},
		"status too high": Fault{Status: 600},
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, http.StatusBadRequest, control(t, http.MethodPost, baseURL+"/_mock/faults", body))
		})
	}
}

func TestFault_OpenAI429SendsRetryAfter(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Status: http.StatusTooManyRequests, Times: 1})

	_, err := openAIClient(t, baseURL).Chat(t.Context(), ask("llama3.2"))

	var providerErr *provider.Error
	require.ErrorAs(t, err, &providerErr)
	assert.Equal(t, time.Second, providerErr.RetryAfter)
}

func TestFault_DelayEndsWhenTheClientLeaves(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{DelayMS: int(time.Hour / time.Millisecond)})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	_, err := geminiClient(t, baseURL).Chat(ctx, ask("gemini-3.6-flash"))

	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestGeminiStatusName(t *testing.T) {
	t.Parallel()
	tests := map[int]string{
		http.StatusBadRequest:          "INVALID_ARGUMENT",
		http.StatusUnauthorized:        "UNAUTHENTICATED",
		http.StatusForbidden:           "PERMISSION_DENIED",
		http.StatusTooManyRequests:     "RESOURCE_EXHAUSTED",
		http.StatusServiceUnavailable:  "UNAVAILABLE",
		http.StatusGatewayTimeout:      "DEADLINE_EXCEEDED",
		http.StatusInternalServerError: "INTERNAL",
		http.StatusBadGateway:          "INTERNAL",
	}
	for status, want := range tests {
		assert.Equal(t, want, geminiStatusName(status), status)
	}
}

func TestFault_CutAfterChunks(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{CutAfterChunks: 2, Times: 1})

	events, err := streamFrom(t, baseURL, "/v1/chat/completions", openAIBody(true))

	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "the connection drops mid-stream")
	assert.Len(t, events, 2)
	assert.NotContains(t, events, doneMarker)
}

func TestFault_StatusBeforeStream(t *testing.T) {
	t.Parallel()
	baseURL := startMock(t)
	addFault(t, baseURL, Fault{Status: http.StatusServiceUnavailable, Times: 1})

	url := baseURL + geminiStreamPath
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(geminiBody()))
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()

	assert.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
}
