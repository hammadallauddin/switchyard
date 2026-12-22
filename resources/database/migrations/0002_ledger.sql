-- The ledger: every gateway call's usage event, as read from Kafka, with
-- daily totals per team and model, and when each key was last used.
-- Raw events are kept for a retention period (internal/app/retention); the
-- totals and last-used times are kept for good.
-- No foreign keys to teams or api_keys: the ledger records what the gateway
-- reported, in whatever order Kafka delivers it, and teams and keys are
-- never deleted.
-- Naming as in 0001_tenancy.
-- Revert: drops the three tables.

-- +goose Up
CREATE TABLE usage_events (
    event_id          uuid        NOT NULL, -- unique per event; redeliveries are ignored
    request_id        text        NOT NULL, -- the call's X-Request-ID, from the client: may repeat
    team_id           uuid        NOT NULL,
    key_id            uuid        NOT NULL,
    provider          text        NOT NULL, -- empty when every attempt failed
    model             text        NOT NULL, -- empty when every attempt failed
    prompt_tokens     integer     NOT NULL,
    completion_tokens integer     NOT NULL, -- includes reasoning_tokens
    reasoning_tokens  integer     NOT NULL,
    cost_micros       bigint      NOT NULL, -- micro-dollars
    usage_estimated   boolean     NOT NULL, -- tokens and cost are the gateway's estimate
    status            smallint    NOT NULL, -- the HTTP status the client got
    latency_ms        integer     NOT NULL,
    fallback_count    integer     NOT NULL,
    streamed          boolean     NOT NULL,
    occurred_at       timestamptz NOT NULL, -- when the call ended, by the gateway
    recorded_at       timestamptz NOT NULL, -- when the ledger stored it
    CONSTRAINT pk_usage_events PRIMARY KEY (event_id),
    CONSTRAINT ck_usage_events_amounts CHECK (
        prompt_tokens >= 0 AND completion_tokens >= 0 AND reasoning_tokens >= 0
        AND cost_micros >= 0 AND latency_ms >= 0 AND fallback_count >= 0
    )
);

-- Serves retention, which deletes the oldest events first.
CREATE INDEX ix_usage_events_occurred_at ON usage_events (occurred_at);

-- One row per team, UTC day and model: what the team spent there.
CREATE TABLE daily_spend_totals (
    team_id           uuid   NOT NULL,
    day               date   NOT NULL, -- the UTC day of occurred_at
    model             text   NOT NULL, -- empty for calls every attempt failed
    prompt_tokens     bigint NOT NULL,
    completion_tokens bigint NOT NULL,
    cost_micros       bigint NOT NULL,
    requests          bigint NOT NULL,
    -- team_id, then day: a team's month is one range of the index.
    CONSTRAINT pk_daily_spend_totals PRIMARY KEY (team_id, day, model)
);

-- Serves the spend reports, which cover a range of days across teams.
CREATE INDEX ix_daily_spend_totals_day ON daily_spend_totals (day);

-- One row per key that has made a call.
CREATE TABLE key_activities (
    key_id       uuid        NOT NULL,
    team_id      uuid        NOT NULL,
    last_used_at timestamptz NOT NULL, -- the latest occurred_at seen
    CONSTRAINT pk_key_activities PRIMARY KEY (key_id)
);

-- +goose Down
DROP TABLE key_activities;
DROP TABLE daily_spend_totals;
DROP TABLE usage_events;
