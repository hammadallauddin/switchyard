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

// TestE2E_ChainFallsBackWhenAKeysQuotaIsGone: the model chain moves on to
// the next entry when the first one's quota is used up.
func TestE2E_ChainFallsBackWhenAKeysQuotaIsGone(t *testing.T) {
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

// TestE2E_ChainExhaustedAnswers502WithEveryAttempt: when every entry in the
// chain fails, the client gets a 502 that lists each attempt.
func TestE2E_ChainExhaustedAnswers502WithEveryAttempt(t *testing.T) {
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
