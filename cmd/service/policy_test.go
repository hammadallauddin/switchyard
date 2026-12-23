//go:build e2e

package main_test

// The policy domain end to end: how the model chain (policy.Route) behaves
// when providers fail. Each scenario runs its own instance over its own
// fake providers, so it can inject faults.

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestScenario_S1_QuotaFallsBackWithoutClientErrors: when the first key's
// quota is used up, the model chain moves on to the next entry and the
// client gets its answer, never the quota error.
func TestScenario_S1_QuotaFallsBackWithoutClientErrors(t *testing.T) {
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

// TestScenario_S8_AllProvidersDown502: when every entry in the chain fails,
// the client gets a bounded 502 that lists each attempt.
func TestScenario_S8_AllProvidersDown502(t *testing.T) {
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

// TestScenario_S7_NewProviderByConfig: a provider of another API type is
// added by config alone (here an OpenAI-compatible endpoint), and the chain
// serves through it with no code change.
func TestScenario_S7_NewProviderByConfig(t *testing.T) {
	t.Parallel()
	compatible := startMock(t)
	port := freePort(t)
	config := "service:\n  name: switchyard-e2e\nproviders:\n" +
		"  - {name: local-openai, type: openai, base_url: " + compatible + "/v1, api_key_env: LOCAL_OPENAI_KEY}\n" +
		"model:\n  attempt_timeout: 5s\n  chain:\n    - {provider: local-openai, model: llama-4-scout}\n" +
		"server:\n  port: " + port + "\n  drain_timeout: 1s\n"
	baseURL := startService(t, port, writeConfig(t, config), fakeKeys, io.Discard)

	answer := do(t, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, answer.code, answer.body)
	assert.Equal(t, "local-openai", answer.header.Get("X-Switchyard-Provider"))
	assert.Contains(t, answer.body, `"model":"llama-4-scout"`)
	assert.Contains(t, do(t, http.MethodGet, compatible+"/_mock/requests", "").body, `"llama-4-scout":1`,
		"the call went to the OpenAI-compatible endpoint")
}
