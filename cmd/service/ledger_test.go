//go:build e2e

package main_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ledgerWait bounds how long a call takes to reach the ledger. It is longer
// than waitFor: other instances the e2e tests start join and leave the
// ledger's consumer group, and a rebalance can take a few heartbeats (3s).
const ledgerWait = 15 * time.Second

// ledgerRows is what the ledger holds for one team.
type ledgerRows struct {
	events   int   // usage_events rows
	cost     int64 // their cost
	requests int64 // daily_spend_totals requests
	totals   int64 // daily_spend_totals cost
}

// ledgerOf reads the ledger's rows for teamID. It runs inside
// require.Eventually, so it reports a failed query as no rows (assertions
// inside the condition's goroutine would only stop that goroutine).
func ledgerOf(t *testing.T, pool *pgxpool.Pool, teamID string) ledgerRows {
	t.Helper()
	var rows ledgerRows
	err := pool.QueryRow(t.Context(),
		"SELECT count(*), coalesce(sum(cost_micros), 0) FROM usage_events WHERE team_id = $1", teamID).
		Scan(&rows.events, &rows.cost)
	if err == nil {
		err = pool.QueryRow(t.Context(),
			"SELECT coalesce(sum(requests), 0), coalesce(sum(cost_micros), 0) FROM daily_spend_totals WHERE team_id = $1",
			teamID).Scan(&rows.requests, &rows.totals)
	}
	if err != nil {
		t.Logf("read the ledger: %v", err)
		return ledgerRows{}
	}
	return rows
}

// TestE2E_EachCallIsRecordedInTheLedgerAndReported: every call's usage
// event, whole or streamed, is read from Kafka into the ledger: one row per
// event, with the cost the event carried, added once to the team's daily
// totals, and the key's last use recorded. The admin API's spend reports
// show the same totals.
func TestE2E_EachCallIsRecordedInTheLedgerAndReported(t *testing.T) {
	t.Parallel()
	teamID, key := newTeamKey(t, `"rps":100,"burst":100,"budget_micros":1000000`)
	whole := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest)
	require.Equal(t, http.StatusOK, whole.code, whole.body)
	streamed := doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", streamRequest)
	require.Equal(t, http.StatusOK, streamed.code, streamed.body)

	events := usageEvents(t, whole.header.Get("X-Request-ID"), streamed.header.Get("X-Request-ID"))
	var charged int64
	for _, event := range events {
		charged += int64(event["cost_micros"].(float64))
	}
	want := ledgerRows{events: 2, cost: charged, requests: 2, totals: charged}
	pool := openDatabase(t)
	require.Eventually(t, func() bool { return ledgerOf(t, pool, teamID) == want }, ledgerWait, tick,
		"the ledger holds both calls once")

	for _, event := range events {
		var stored string
		require.NoError(t, pool.QueryRow(t.Context(),
			"SELECT request_id FROM usage_events WHERE event_id = $1", event["event_id"]).Scan(&stored))
		assert.Equal(t, event["request_id"], stored)
	}
	var keyTeam string
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT team_id FROM key_activities WHERE key_id = $1", events[whole.header.Get("X-Request-ID")]["key_id"]).
		Scan(&keyTeam))
	assert.Equal(t, teamID, keyTeam)

	month := time.Now().UTC().Format("2006-01")
	status, spend := adminDo(t, http.MethodGet, "/admin/v1/spend/month-to-date?team="+teamID+"&month="+month, "")
	require.Equal(t, http.StatusOK, status, spend)
	assert.InDelta(t, charged, spend["cost_micros"], 0)

	today := time.Now().UTC().Format(time.DateOnly)
	status, report := adminDo(t, http.MethodGet, "/admin/v1/reports/spend?group_by=team&from="+today+"&to="+today, "")
	require.Equal(t, http.StatusOK, status, report)
	assert.Contains(t, report["data"], map[string]any{
		"group": teamID, "requests": 2.0, "cost_micros": float64(charged),
		"prompt_tokens": sumOf(events, "prompt_tokens"), "completion_tokens": sumOf(events, "completion_tokens"),
	})

	status, keys := adminDo(t, http.MethodGet, "/admin/v1/keys/last-used", "")
	require.Equal(t, http.StatusOK, status, keys)
	var listed bool
	for _, key := range keys["data"].([]any) {
		listed = listed || key.(map[string]any)["team_id"] == teamID
	}
	assert.True(t, listed, "the team's key is listed")
}

// sumOf adds up a numeric field of every event.
func sumOf(events map[string]map[string]any, field string) float64 {
	var sum float64
	for _, event := range events {
		sum += event[field].(float64)
	}
	return sum
}
