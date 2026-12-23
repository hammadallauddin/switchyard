//go:build e2e

package main_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/hammadallauddin/switchyard/internal/testutil"
)

const usageTopic = "switchyard.usage.v1"

// usageEvents reads the usage topic until it has an event for each request
// ID in want, and returns them by request ID.
func usageEvents(t *testing.T, want ...string) map[string]map[string]any {
	t.Helper()
	consumer, err := kgo.NewClient(kgo.SeedBrokers(kafkaBroker), kgo.ConsumeTopics(usageTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	defer consumer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	wanted := map[string]bool{}
	for _, id := range want {
		wanted[id] = true
	}
	events := map[string]map[string]any{}
	for len(events) < len(want) {
		fetches := consumer.PollFetches(ctx)
		require.NoError(t, ctx.Err(), "events seen so far: %v", events)
		fetches.EachRecord(func(record *kgo.Record) {
			require.Len(t, record.Headers, 1)
			id := string(record.Headers[0].Value)
			if !wanted[id] {
				return
			}
			var payload map[string]any
			require.NoError(t, json.Unmarshal(record.Value, &payload))
			assert.Equal(t, payload["team_id"], string(record.Key), "keyed by team")
			events[id] = payload
		})
	}
	return events
}

// costOf is what the call that got answer cost, from its usage event.
func costOf(t *testing.T, answer reply) int64 {
	t.Helper()
	id := answer.header.Get("X-Request-ID")
	return int64(usageEvents(t, id)[id]["cost_micros"].(float64))
}

// monthSpend reads a team's spend counter for this month from Valkey.
func monthSpend(t *testing.T, teamID string) int64 {
	t.Helper()
	store := redis.NewClient(&redis.Options{Addr: valkeyAddr, Username: testutil.ValkeyUser, Password: testValkeyPassword})
	t.Cleanup(func() { _ = store.Close() })
	value, err := store.Get(t.Context(), "spend:{"+teamID+"}:"+time.Now().UTC().Format("2006-01")).Result()
	require.NoError(t, err)
	spent, err := strconv.ParseInt(value, 10, 64)
	require.NoError(t, err)
	return spent
}

// TestE2E_ACallIsChargedToItsTeamAndRecorded: a team with budget gets its
// answer, whole or streamed; each call's real cost lands in the team's
// month in Valkey, and a usage event per call on Kafka carries the same
// cost, the request ID and who called.
func TestE2E_ACallIsChargedToItsTeamAndRecorded(t *testing.T) {
	t.Parallel()
	teamID, key := newTeamKey(t, `"rps":100,"burst":100,"budget_micros":1000000`)

	whole := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, whole.code, whole.body)
	streamed := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", streamRequest)
	require.Equal(t, http.StatusOK, streamed.code, streamed.body)
	wholeID, streamedID := whole.header.Get("X-Request-ID"), streamed.header.Get("X-Request-ID")

	events := usageEvents(t, wholeID, streamedID)
	var charged float64
	for id, wantStreamed := range map[string]bool{wholeID: false, streamedID: true} {
		event := events[id]
		assert.Equal(t, teamID, event["team_id"])
		assert.NotEmpty(t, event["key_id"])
		assert.NotEmpty(t, event["event_id"], "each event has its own ID")
		assert.Equal(t, "gemini-primary", event["provider"])
		assert.InDelta(t, 200, event["status"], 0)
		assert.Equal(t, wantStreamed, event["streamed"])
		assert.Equal(t, false, event["usage_estimated"])
		assert.Positive(t, event["prompt_tokens"])
		assert.Positive(t, event["cost_micros"])
		charged += event["cost_micros"].(float64)
	}
	// A stream settles just after its last chunk: wait for both charges.
	require.Eventually(t, func() bool { return float64(monthSpend(t, teamID)) == charged }, waitFor, tick,
		"the counter holds the real costs, not the reservations")
}

// TestE2E_ATeamOverItsBudgetIsRefused: a call that could cost more than the
// team has left is refused before any provider is called, with 429
// budget_exceeded, and nothing is charged.
func TestE2E_ATeamOverItsBudgetIsRefused(t *testing.T) {
	t.Parallel()
	// The chain's most expensive answer is 2048 tokens at $2 per million:
	// about 4,100 micro-dollars, more than this team's budget.
	teamID, key := newTeamKey(t, `"rps":100,"burst":100,"budget_micros":1000`)

	refused := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest)
	assert.Equal(t, http.StatusTooManyRequests, refused.code, refused.body)
	assert.Contains(t, refused.body, `"code":"budget_exceeded"`)
	assert.Zero(t, monthSpend(t, teamID))

	// A smaller max_tokens fits: 100 tokens at $2 per million is 200 micros.
	small := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions",
		`{"max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, http.StatusOK, small.code, small.body)
}

// TestE2E_ALostBudgetCounterIsReseededFromTheLedger: when a team's month
// counter is gone from Valkey (expired, or Valkey lost its data), the next
// call starts it again from what the ledger has recorded, so the team's
// earlier spend still counts against its budget.
func TestE2E_ALostBudgetCounterIsReseededFromTheLedger(t *testing.T) {
	t.Parallel()
	teamID, key := newTeamKey(t, `"rps":100,"burst":100,"budget_micros":1000000`)
	first := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, first.code, first.body)
	firstCost := costOf(t, first)
	pool := openDatabase(t)
	require.Eventually(t, func() bool { return ledgerOf(t, pool, teamID).totals == firstCost }, ledgerWait, tick,
		"the ledger has recorded the first call")

	store := redis.NewClient(&redis.Options{Addr: valkeyAddr, Username: testutil.ValkeyUser, Password: testValkeyPassword})
	t.Cleanup(func() { _ = store.Close() })
	counter := "spend:{" + teamID + "}:" + time.Now().UTC().Format("2006-01")
	require.NoError(t, store.Del(t.Context(), counter).Err())

	second := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, second.code, second.body)
	secondCost := costOf(t, second)
	assert.Equal(t, firstCost+secondCost, monthSpend(t, teamID), "seeded with the first call, then charged the second")
}

// TestScenario_S2_RunawayJobStoppedAtBudget: a job calling in a loop is
// refused with 429 budget_exceeded once its team's budget is spent, and
// stays refused; the team is never charged more than its budget.
func TestScenario_S2_RunawayJobStoppedAtBudget(t *testing.T) {
	t.Parallel()
	const budget = 2000
	teamID, key := newTeamKey(t, `"rps":1000,"burst":1000,"budget_micros":`+strconv.Itoa(budget))
	// max_tokens 100 reserves about 200 micros a call; each settles at its
	// real, smaller cost, so the loop spends the budget over a few dozen calls.
	small := `{"max_tokens":100,"messages":[{"role":"user","content":"again"}]}`

	answered := 0
	var refused reply
	for range 500 {
		answer := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", small)
		if answer.code != http.StatusOK {
			refused = answer
			break
		}
		answered++
	}
	require.Equal(t, http.StatusTooManyRequests, refused.code, "stopped within 500 calls: %s", refused.body)
	assert.Contains(t, refused.body, `"code":"budget_exceeded"`)
	assert.Positive(t, answered)
	assert.LessOrEqual(t, monthSpend(t, teamID), int64(budget), "never charged more than the budget")
	again := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", small)
	assert.Equal(t, http.StatusTooManyRequests, again.code, "it stays refused")
}

// TestScenario_RedisOutageBudgetDegraded: when Valkey goes down, a replica
// keeps answering a team whose month it already knows, spending from its
// share of what was left, and reports itself degraded; a team it knows
// nothing about is refused with 503 budget_unavailable instead of being let
// through unchecked.
func TestScenario_RedisOutageBudgetDegraded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), containerTimeout)
	defer cancel()
	store, err := testutil.StartValkey(ctx, 0, testValkeyPassword)
	require.NoError(t, err)
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), containerTimeout)
		defer stopCancel()
		_ = store.Stop(stopCtx)
	})
	port := freePort(t)
	replica := startService(t, port, replicaConfig(t, port, startMock(t), store.Addr), testEnv, io.Discard)

	_, known := newTeamKey(t, `"rps":100,"burst":100,"budget_micros":1000000`)
	_, unknown := newTeamKey(t, `"rps":100,"burst":100,"budget_micros":1000000`)
	call := func(key string) reply {
		return doAs(t, key, http.MethodPost, replica+"/v1/chat/completions", chatRequest)
	}
	require.Eventually(t, func() bool { return call(known).code == http.StatusOK }, waitFor, tick,
		"the replica has the key and has seen the team's month")
	require.Eventually(t, func() bool { // accepted, and nothing spent: an empty body is a 400
		return doAs(t, unknown, http.MethodPost, replica+"/v1/chat/completions", "{}").code == http.StatusBadRequest
	}, waitFor, tick, "the replica has the other team's key")

	require.NoError(t, store.Stop(ctx))
	degraded := call(known)
	assert.Equal(t, http.StatusOK, degraded.code, degraded.body)
	refused := call(unknown)
	assert.Equal(t, http.StatusServiceUnavailable, refused.code, refused.body)
	assert.Contains(t, refused.body, `"code":"budget_unavailable"`)
	assert.Contains(t, do(t, http.MethodGet, replica+"/metrics", "").body, "switchyard_budget_degraded 1")
}
