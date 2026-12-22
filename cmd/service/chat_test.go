//go:build e2e

package main_test

// The chat domain end to end: answering a chat request (chat.Request) through
// the gateway, plain and streamed, and refusing requests the domain rejects.

import (
	"encoding/json"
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

// TestE2E_ChatRejectsInvalidRequests: requests that break the chat domain's
// rules (or are not JSON) get a 400 naming the problem.
func TestE2E_ChatRejectsInvalidRequests(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"no messages":     `{"messages":[]}`,
		"unknown role":    `{"messages":[{"role":"tool","content":"hi"}]}`,
		"tools":           `{"tools":[{"type":"function"}],"messages":[{"role":"user","content":"hi"}]}`,
		"several choices": `{"n":2,"messages":[{"role":"user","content":"hi"}]}`,
		"not json":        `{"messages":`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := do(t, http.MethodPost, serviceURL+"/v1/chat/completions", body)
			assert.Equal(t, http.StatusBadRequest, answer.code, answer.body)
			assert.Contains(t, answer.body, `"type":"invalid_request_error"`)
		})
	}
}
