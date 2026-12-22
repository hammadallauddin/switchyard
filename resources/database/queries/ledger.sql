-- The ledger's queries. Each lookup hits an index: pk_usage_events,
-- ix_usage_events_occurred_at, pk_daily_spend_totals,
-- ix_daily_spend_totals_day, pk_key_activities.

-- name: InsertUsageEvent :execrows
-- Stores an event unless its event_id is already stored (a redelivery):
-- 1 row inserted, or 0. Checked against pk_usage_events.
INSERT INTO usage_events (
    event_id, request_id, team_id, key_id, provider, model,
    prompt_tokens, completion_tokens, reasoning_tokens, cost_micros, usage_estimated,
    status, latency_ms, fallback_count, streamed, occurred_at, recorded_at
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
ON CONFLICT (event_id) DO NOTHING;

-- name: AddDailySpend :exec
-- Adds one call to its team's day and model; the row is found by
-- pk_daily_spend_totals.
INSERT INTO daily_spend_totals (team_id, day, model, prompt_tokens, completion_tokens, cost_micros, requests)
VALUES ($1, $2, $3, $4, $5, $6, 1)
ON CONFLICT (team_id, day, model) DO UPDATE
SET prompt_tokens     = daily_spend_totals.prompt_tokens + excluded.prompt_tokens,
    completion_tokens = daily_spend_totals.completion_tokens + excluded.completion_tokens,
    cost_micros       = daily_spend_totals.cost_micros + excluded.cost_micros,
    requests          = daily_spend_totals.requests + 1;

-- name: TouchKeyActivity :exec
-- Records a key's use; events may arrive out of order, so the latest time
-- wins. The row is found by pk_key_activities.
INSERT INTO key_activities (key_id, team_id, last_used_at)
VALUES ($1, $2, $3)
ON CONFLICT (key_id) DO UPDATE
SET last_used_at = greatest(key_activities.last_used_at, excluded.last_used_at);

-- name: SpendBetween :one
-- What a team spent on days [from_day, to_day]: one range of
-- pk_daily_spend_totals (team_id, day).
SELECT coalesce(sum(cost_micros), 0)::bigint AS cost_micros
FROM daily_spend_totals
WHERE team_id = sqlc.arg(team_id)
  AND day BETWEEN sqlc.arg(from_day) AND sqlc.arg(to_day);

-- name: SpendByTeam :many
-- Totals per team over days [from_day, to_day]; ix_daily_spend_totals_day
-- finds the days.
SELECT
    team_id::text AS grouping,
    sum(prompt_tokens)::bigint AS prompt_tokens,
    sum(completion_tokens)::bigint AS completion_tokens,
    sum(cost_micros)::bigint AS cost_micros,
    sum(requests)::bigint AS requests
FROM daily_spend_totals
WHERE day BETWEEN sqlc.arg(from_day) AND sqlc.arg(to_day)
GROUP BY team_id
ORDER BY team_id;

-- name: SpendByModel :many
-- Totals per model over days [from_day, to_day]; ix_daily_spend_totals_day
-- finds the days.
SELECT
    model AS grouping,
    sum(prompt_tokens)::bigint AS prompt_tokens,
    sum(completion_tokens)::bigint AS completion_tokens,
    sum(cost_micros)::bigint AS cost_micros,
    sum(requests)::bigint AS requests
FROM daily_spend_totals
WHERE day BETWEEN sqlc.arg(from_day) AND sqlc.arg(to_day)
GROUP BY model
ORDER BY model;

-- name: SpendByDay :many
-- Totals per day over days [from_day, to_day]; ix_daily_spend_totals_day
-- finds the days.
SELECT
    to_char(day, 'YYYY-MM-DD') AS grouping,
    sum(prompt_tokens)::bigint AS prompt_tokens,
    sum(completion_tokens)::bigint AS completion_tokens,
    sum(cost_micros)::bigint AS cost_micros,
    sum(requests)::bigint AS requests
FROM daily_spend_totals
WHERE day BETWEEN sqlc.arg(from_day) AND sqlc.arg(to_day)
GROUP BY day
ORDER BY day;

-- name: KeyActivities :many
-- When each key was last used, most recent first. Keys number in the
-- thousands at most and the whole table is read, so a sort beats an index.
SELECT key_id, team_id, last_used_at
FROM key_activities
ORDER BY last_used_at DESC, key_id;

-- name: DeleteUsageEventsBefore :execrows
-- Deletes up to batch_size events older than cutoff, so one call never
-- holds locks for long; ix_usage_events_occurred_at finds them.
DELETE FROM usage_events
WHERE usage_events.event_id IN (
    SELECT old.event_id
    FROM usage_events AS old
    WHERE old.occurred_at < sqlc.arg(cutoff)
    LIMIT sqlc.arg(batch_size)
);

-- name: TryLockRetention :one
-- Takes the session-level advisory lock that lets one replica at a time
-- delete old events; false when another session holds it.
SELECT pg_try_advisory_lock(hashtext('switchyard.ledger.retention')) AS locked;

-- name: UnlockRetention :one
-- Releases the lock TryLockRetention took, on the same session.
SELECT pg_advisory_unlock(hashtext('switchyard.ledger.retention')) AS unlocked;
