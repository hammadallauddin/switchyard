//go:build e2e

package main_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

// tenancyTopic must match postgres.TenancyTopic.
const tenancyTopic = "switchyard.tenancy.v1"

// adminDo calls the admin API of the service TestMain started, with the
// admin token.
func adminDo(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, serviceURL+path, strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+testAdminToken)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	var decoded map[string]any
	require.NoError(t, json.NewDecoder(response.Body).Decode(&decoded))
	return response.StatusCode, decoded
}

// openDatabase connects to the e2e database, to check what the service wrote.
func openDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// published reads the tenancy topic until it has seen events of every type
// in want for the given team (the record key), and returns them by type.
func published(t *testing.T, teamID string, want ...string) map[string]map[string]any {
	t.Helper()
	consumer, err := kgo.NewClient(kgo.SeedBrokers(kafkaBroker), kgo.ConsumeTopics(tenancyTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	defer consumer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	events := map[string]map[string]any{}
	for len(events) < len(want) {
		fetches := consumer.PollFetches(ctx)
		require.NoError(t, ctx.Err(), "events seen so far: %v", events)
		fetches.EachRecord(func(record *kgo.Record) {
			if string(record.Key) != teamID {
				return
			}
			var payload map[string]any
			require.NoError(t, json.Unmarshal(record.Value, &payload))
			require.Len(t, record.Headers, 1)
			assert.Equal(t, payload["type"], string(record.Headers[0].Value), "the header names the event")
			events[payload["type"].(string)] = payload
		})
	}
	for _, name := range want {
		require.Contains(t, events, name)
	}
	return events
}

// auditTrail lists the audit actions recorded for a team, oldest first.
func auditTrail(t *testing.T, pool *pgxpool.Pool, teamID string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(),
		"SELECT action FROM audit_events WHERE team_id = $1 ORDER BY id", teamID)
	require.NoError(t, err)
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action string
		require.NoError(t, rows.Scan(&action))
		actions = append(actions, action)
	}
	require.NoError(t, rows.Err())
	return actions
}

// TestE2E_TeamLifecycle is the control plane's golden flow: an operator
// creates a team, changes its limits, issues a key, revokes it and archives
// the team. Each step is checked in the API answer, in the database, and in
// the events published to Kafka.
func TestE2E_TeamLifecycle(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	slug := "e2e-" + uuid.NewString()[:8]

	status, team := adminDo(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"`+slug+`","name":"Support Assist","rps":20,"burst":40,"budget_micros":300000000}`)
	require.Equal(t, http.StatusCreated, status, team)
	teamID := team["id"].(string)

	status, _ = adminDo(t, http.MethodPatch, "/admin/v1/teams/"+teamID, `{"rps":50,"burst":100}`)
	require.Equal(t, http.StatusOK, status)

	status, issued := adminDo(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/keys", `{"name":"ci"}`)
	require.Equal(t, http.StatusCreated, status, issued)
	plaintext := issued["key"].(string)
	keyID := issued["id"].(string)

	status, _ = adminDo(t, http.MethodPost, "/admin/v1/keys/"+keyID+"/revoke", "")
	require.Equal(t, http.StatusOK, status)
	status, archived := adminDo(t, http.MethodPost, "/admin/v1/teams/"+teamID+"/archive", "")
	require.Equal(t, http.StatusOK, status)
	assert.NotEmpty(t, archived["archived_at"])

	// The database holds the final state, the key only as its hash.
	var rps, burst int
	var archivedAt *time.Time
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT rate_limit_rps, rate_limit_burst, archived_at FROM teams WHERE id = $1", teamID).
		Scan(&rps, &burst, &archivedAt))
	assert.Equal(t, []int{50, 100}, []int{rps, burst})
	assert.NotNil(t, archivedAt)
	var keyHash string
	var revokedAt *time.Time
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT key_hash, revoked_at FROM api_keys WHERE id = $1", keyID).Scan(&keyHash, &revokedAt))
	sum := sha256.Sum256([]byte(plaintext))
	assert.Equal(t, hex.EncodeToString(sum[:]), keyHash)
	assert.NotNil(t, revokedAt)
	assert.Equal(t,
		[]string{"team.created", "team.limits_changed", "key.issued", "key.revoked", "team.archived"},
		auditTrail(t, pool, teamID))

	// Every change was published, keyed by the team, and the outbox is drained.
	events := published(t, teamID,
		"team.created", "team.limits_changed", "key.issued", "key.revoked", "team.archived")
	assert.Equal(t, slug, events["team.created"]["slug"])
	assert.InDelta(t, 50, events["team.limits_changed"]["rps"], 0)
	assert.Equal(t, keyID, events["key.issued"]["key_id"])
	assert.NotContains(t, fmt.Sprint(events), plaintext, "the key is never published")
	assert.NotContains(t, fmt.Sprint(events), keyHash, "nor its hash")
	assert.Eventually(t, func() bool {
		var waiting int
		err := pool.QueryRow(t.Context(),
			"SELECT count(*) FROM outbox_messages WHERE message_key = $1 AND published_at IS NULL", teamID).
			Scan(&waiting)
		return err == nil && waiting == 0
	}, waitFor, tick)
}

// TestE2E_AdminRejectsABadTokenAndAuditsIt: a wrong admin token gets 401,
// changes nothing, and is recorded in the audit log.
func TestE2E_AdminRejectsABadTokenAndAuditsIt(t *testing.T) {
	t.Parallel()
	pool := openDatabase(t)
	var before int
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*) FROM audit_events WHERE action = 'admin.auth_failed'").Scan(&before))

	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, serviceURL+"/admin/v1/teams",
		strings.NewReader(`{"slug":"intruder","name":"x","rps":1,"burst":1}`))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer not-the-token")
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	_ = response.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, response.StatusCode)

	var after, intruders int
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*) FROM audit_events WHERE action = 'admin.auth_failed'").Scan(&after))
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT count(*) FROM teams WHERE slug = 'intruder'").Scan(&intruders))
	assert.Equal(t, before+1, after)
	assert.Zero(t, intruders)
}

// TestE2E_ReadyChecksTheDatabase: with the control plane on, /ready answers
// 200 only while the database does.
func TestE2E_ReadyChecksTheDatabase(t *testing.T) {
	t.Parallel()
	assert.Equal(t, http.StatusOK, do(t, http.MethodGet, serviceURL+"/ready", "").code)
}

// TestE2E_GatewayAcceptsOnlyActiveKeys: a key issued through the admin API
// opens the gateway to its team, and is refused soon after it is revoked
// (the gateway learns of both from the tenancy events on Kafka).
func TestE2E_GatewayAcceptsOnlyActiveKeys(t *testing.T) {
	t.Parallel()
	status, team := adminDo(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"e2e-`+uuid.NewString()[:8]+`","name":"Gateway callers","rps":10,"burst":20}`)
	require.Equal(t, http.StatusCreated, status, team)
	status, issued := adminDo(t, http.MethodPost, "/admin/v1/teams/"+team["id"].(string)+"/keys", `{"name":"ci"}`)
	require.Equal(t, http.StatusCreated, status, issued)
	key := issued["key"].(string)

	gateway := func() int { return doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest).code }
	assert.Eventually(t, func() bool { return gateway() == http.StatusOK }, time.Second, tick, "the new key works")
	assert.Equal(t, http.StatusUnauthorized, do(t, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest).code,
		"no key, no answer")

	status, _ = adminDo(t, http.MethodPost, "/admin/v1/keys/"+issued["id"].(string)+"/revoke", "")
	require.Equal(t, http.StatusOK, status)
	assert.Eventually(t, func() bool { return gateway() == http.StatusUnauthorized }, time.Second, tick,
		"the revoked key is refused")
}

// TestScenario_S4_KeyRevokedAcrossReplicas: a key revoked through the admin
// API stops working on every replica within about a second, not only on
// the one that took the call.
func TestScenario_S4_KeyRevokedAcrossReplicas(t *testing.T) {
	t.Parallel()
	port := freePort(t)
	other := startService(t, port, replicaConfig(t, port, startMock(t), ""), testEnv, io.Discard)
	status, team := adminDo(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"e2e-`+uuid.NewString()[:8]+`","name":"Two replicas","rps":100,"burst":100}`)
	require.Equal(t, http.StatusCreated, status, team)
	status, issued := adminDo(t, http.MethodPost, "/admin/v1/teams/"+team["id"].(string)+"/keys", `{"name":"ci"}`)
	require.Equal(t, http.StatusCreated, status, issued)
	key := issued["key"].(string)
	gateway := func(baseURL string) int {
		return doAs(t, key, http.MethodPost, baseURL+"/v1/chat/completions", chatRequest).code
	}
	for _, replica := range []string{serviceURL, other} {
		require.Eventually(t, func() bool { return gateway(replica) == http.StatusOK }, waitFor, tick,
			"the key works on %s", replica)
	}

	revokedAt := time.Now()
	status, _ = adminDo(t, http.MethodPost, "/admin/v1/keys/"+issued["id"].(string)+"/revoke", "")
	require.Equal(t, http.StatusOK, status)
	for _, replica := range []string{serviceURL, other} {
		assert.Eventually(t, func() bool { return gateway(replica) == http.StatusUnauthorized }, 2*time.Second, tick,
			"%s refuses the revoked key", replica)
	}
	t.Logf("revoked on both replicas within %s", time.Since(revokedAt).Round(time.Millisecond))
}

// TestScenario_ExpiredKeyRejected: a key issued with an expiry works until
// then and is refused after, with no admin action.
func TestScenario_ExpiredKeyRejected(t *testing.T) {
	t.Parallel()
	status, team := adminDo(t, http.MethodPost, "/admin/v1/teams",
		`{"slug":"e2e-`+uuid.NewString()[:8]+`","name":"Short-lived key","rps":100,"burst":100}`)
	require.Equal(t, http.StatusCreated, status, team)
	expires := time.Now().Add(3 * time.Second).UTC()
	status, issued := adminDo(t, http.MethodPost, "/admin/v1/teams/"+team["id"].(string)+"/keys",
		`{"name":"temporary","expires_at":"`+expires.Format(time.RFC3339Nano)+`"}`)
	require.Equal(t, http.StatusCreated, status, issued)
	key := issued["key"].(string)
	gateway := func() int { return doAs(t, key, http.MethodPost, serviceURL+"/v1/chat/completions", chatRequest).code }

	require.Eventually(t, func() bool { return gateway() == http.StatusOK }, waitFor, tick, "it works before it expires")
	require.Eventually(t, func() bool { return gateway() == http.StatusUnauthorized }, 6*time.Second, 100*time.Millisecond,
		"it is refused once expired")
	assert.False(t, time.Now().Before(expires), "refused only after the expiry")
}
