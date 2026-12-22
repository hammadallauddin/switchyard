//go:build e2e

package main_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/mock/llm"
)

const (
	// chatRequest is the smallest chat completion request.
	chatRequest = `{"model":"anything","messages":[{"role":"user","content":"hi"}]}`
	// streamRequest asks for the same answer as server-sent events.
	streamRequest = `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`
)

// TestE2E_ChatCompletion uses the service TestMain started, with the
// shipped test profile, for a plain and a streamed answer.
func TestE2E_ChatCompletion(t *testing.T) {
	t.Parallel()
	baseURL := serviceURL

	assert.Equal(t, http.StatusOK, do(t, http.MethodGet, baseURL+"/ready", "").code)

	answer := do(t, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, answer.code, answer.body)
	assert.Equal(t, "gemini-primary", answer.header.Get("X-Switchyard-Provider"))
	assert.NotEmpty(t, answer.header.Get("X-Request-ID"))
	assert.Contains(t, answer.body, llm.DefaultReply)
	assert.Contains(t, answer.body, `"model":"gemini-3.6-flash"`, "the model that answered")

	stream := do(t, http.MethodPost, baseURL+"/v1/chat/completions", streamRequest)
	require.Equal(t, http.StatusOK, stream.code, stream.body)
	data := events(stream.body)
	require.GreaterOrEqual(t, len(data), 3)
	assert.Equal(t, "[DONE]", data[len(data)-1])
	assert.Contains(t, data[len(data)-2], `"finish_reason":"stop"`)
	var text strings.Builder
	for _, payload := range data[:len(data)-1] {
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		require.NoError(t, json.Unmarshal([]byte(payload), &chunk))
		text.WriteString(chunk.Choices[0].Delta.Content)
	}
	assert.Equal(t, llm.DefaultReply, text.String())
}

func TestE2E_GeminiQuotaFallsBackToSecondKey(t *testing.T) {
	t.Parallel()
	primary, secondary := startMock(t), startMock(t)
	addFault(t, primary, `{"status":429}`) // key A's quota is gone, for good
	port := freePort(t)
	baseURL := startService(t, port,
		writeConfig(t, gatewayConfig(port, [2]string{"gemini-primary", primary}, [2]string{"gemini-secondary", secondary})),
		fakeKeys, io.Discard)

	answer := do(t, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, answer.code, answer.body)
	assert.Equal(t, "gemini-secondary", answer.header.Get("X-Switchyard-Provider"))
	assert.Contains(t, do(t, http.MethodGet, primary+"/_mock/requests", "").body, `"gemini-3.6-flash":1`,
		"key A was tried once: its quota error asks for a longer wait than backoff_max, so no retry")
}

func TestE2E_AllProvidersDown502ListsAttempts(t *testing.T) {
	t.Parallel()
	primary, secondary := startMock(t), startMock(t)
	addFault(t, primary, `{"status":503}`)
	addFault(t, secondary, `{"status":500}`)
	port := freePort(t)
	baseURL := startService(t, port,
		writeConfig(t, gatewayConfig(port, [2]string{"gemini-primary", primary}, [2]string{"gemini-secondary", secondary})),
		fakeKeys, io.Discard)

	answer := do(t, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest)
	assert.Equal(t, http.StatusBadGateway, answer.code)
	var body struct {
		Error struct {
			Code     string           `json:"code"`
			Attempts []map[string]any `json:"attempts"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer.body), &body))
	assert.Equal(t, "upstream_unavailable", body.Error.Code)
	assert.Len(t, body.Error.Attempts, 4, "two tries on each key")
}
