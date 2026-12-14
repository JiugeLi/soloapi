-- OBS-01: durable request_log_outbox, hourly rollup metrics, and protocol/cache telemetry columns.

ALTER TABLE request_logs
    ADD COLUMN IF NOT EXISTS protocol TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS cache_read_tokens INT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cache_write_tokens INT NOT NULL DEFAULT 0;

ALTER TABLE usage_hourly_rollups
    ADD COLUMN IF NOT EXISTS undercollected_nano_usd BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS input_tokens BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS output_tokens BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE TABLE IF NOT EXISTS request_log_outbox (
    id            UUID PRIMARY KEY,
    request_id    TEXT NOT NULL UNIQUE,
    payload       JSONB NOT NULL,
    attempts      INT NOT NULL DEFAULT 0,
    last_error    TEXT NOT NULL DEFAULT '',
    next_retry_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS request_log_outbox_retry_idx
    ON request_log_outbox (next_retry_at, created_at);
