//go:build e2e

package main_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ledgerRows is what the ledger holds for one team.
type ledgerRows struct {
	events   int   // usage_events rows
	cost     int64 // their cost
	requests int64 // daily_spend_totals requests
	totals   int64 // daily_spend_totals cost
}

func ledgerOf(t *testing.T, teamID string) ledgerRows {
	t.Helper()
	pool := openDatabase(t)
	var rows ledgerRows
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*), coalesce(sum(cost_micros), 0) FROM usage_events WHERE team_id = $1", teamID).
		Scan(&rows.events, &rows.cost))
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT coalesce(sum(requests), 0), coalesce(sum(cost_micros), 0) FROM daily_spend_totals WHERE team_id = $1",
		teamID).Scan(&rows.requests, &rows.totals))
	return rows
}

// TestE2E_EachCallIsRecordedInTheLedger: every call's usage event, whole or
// streamed, is read from Kafka into the ledger: one row per event, with the
// cost the event carried, added once to the team's daily totals, and the
// key's last use recorded.
func TestE2E_EachCallIsRecordedInTheLedger(t *testing.T) {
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
	require.Eventually(t, func() bool { return ledgerOf(t, teamID) == want }, waitFor, tick,
		"the ledger holds both calls once")

	pool := openDatabase(t)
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
}
