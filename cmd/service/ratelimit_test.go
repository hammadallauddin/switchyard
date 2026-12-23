//go:build e2e

package main_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hammadallauddin/switchyard/internal/testutil"
)

// newTeamKey creates a team with the given limits and returns its id and a
// key the gateway already accepts.
func newTeamKey(t *testing.T, limits string) (string, string) {
	t.Helper()
	status, team := adminDo(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"e2e-`+uuid.NewString()[:8]+`","name":"E2E team",`+limits+`}`)
	require.Equal(t, http.StatusCreated, status, team)
	teamID := team["id"].(string)
	status, issued := adminDo(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/keys", `{"name":"e2e"}`)
	require.Equal(t, http.StatusCreated, status, issued)
	key := issued["key"].(string)
	require.Eventually(t, func() bool { // accepted: an empty body is a 400, not a 401
		return doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", "{}").code != http.StatusUnauthorized
	}, waitFor, tick)
	return teamID, key
}

// TestE2E_RateLimitHoldsATeamToItsBurst: a team allowed 1 request a second
// with a burst of 3 gets 3 answers (the key check above took one token),
// then 429 with Retry-After; its bucket lives in Valkey, shared by every
// replica, and expires when idle.
func TestE2E_RateLimitHoldsATeamToItsBurst(t *testing.T) {
	t.Parallel()
	teamID, key := newTeamKey(t, `"rps":1,"burst":3`)

	codes := make([]int, 0, 3)
	for range 3 {
		codes = append(codes, doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest).code)
	}
	limited := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest)
	assert.Equal(t, []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests}, codes,
		"the key check took one of the 3 tokens")
	assert.Equal(t, http.StatusTooManyRequests, limited.code, limited.body)
	assert.Equal(t, "1", limited.header.Get("Retry-After"))
	assert.Contains(t, limited.body, `"code":"rate_limit_exceeded"`)

	store := redis.NewClient(&redis.Options{Addr: valkeyAddr, Username: testutil.ValkeyUser, Password: testValkeyPassword})
	t.Cleanup(func() { _ = store.Close() })
	ttl, err := store.PTTL(t.Context(), "ratelimit:{"+teamID+"}").Result()
	require.NoError(t, err)
	assert.Positive(t, ttl, "an idle bucket expires")
}

// TestScenario_S3_NoisyNeighbourIsolated: one team flooding the gateway is
// held to its own rate limit, while another team's calls in the same moment
// all get answers.
func TestScenario_S3_NoisyNeighbourIsolated(t *testing.T) {
	t.Parallel()
	_, noisy := newTeamKey(t, `"rps":1,"burst":2`)
	_, quiet := newTeamKey(t, `"rps":50,"burst":50`)

	limited, quietCodes := make([]int, 0, 10), make([]int, 0, 10)
	for range 10 {
		limited = append(limited, doAs(t, noisy, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest).code)
		quietCodes = append(quietCodes, doAs(t, quiet, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest).code)
	}
	assert.Contains(t, limited, http.StatusTooManyRequests, "the noisy team is limited")
	for _, code := range quietCodes {
		assert.Equal(t, http.StatusOK, code, "the quiet team is not: %v", quietCodes)
	}
}
