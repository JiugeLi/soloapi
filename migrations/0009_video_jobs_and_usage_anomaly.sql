-- Durable video generation jobs and upstream usage anomaly audit metadata.

CREATE TABLE IF NOT EXISTS video_jobs (
    id                UUID PRIMARY KEY,
    workspace_id      UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id            UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    api_key_id        UUID REFERENCES api_keys(id) ON DELETE SET NULL,
    hold_id           UUID REFERENCES wallet_holds(id) ON DELETE SET NULL,
    capability_id     UUID REFERENCES capabilities(id) ON DELETE SET NULL,
    capability_slug   TEXT NOT NULL,
    provider_id       UUID REFERENCES providers(id) ON DELETE SET NULL,
    provider_slug     TEXT NOT NULL DEFAULT '',
    upstream_job_id   TEXT NOT NULL DEFAULT '',
    upstream_model    TEXT NOT NULL DEFAULT '',
    status            TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'in_progress', 'completed', 'failed', 'cancelled', 'deleted')),
    prompt            TEXT NOT NULL DEFAULT '',
    seconds           INT NOT NULL DEFAULT 5,
    size              TEXT NOT NULL DEFAULT '',
    content_url       TEXT NOT NULL DEFAULT '',
    error_message     TEXT NOT NULL DEFAULT '',
    charge_nano_usd   BIGINT NOT NULL DEFAULT 0,
    cost_nano_usd     BIGINT NOT NULL DEFAULT 0,
    request_payload   JSONB NOT NULL DEFAULT '{}'::jsonb,
    upstream_response JSONB NOT NULL DEFAULT '{}'::jsonb,
    settled_at        TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS video_jobs_owner_created_idx
    ON video_jobs (workspace_id, app_id, user_id, created_at DESC);

CREATE INDEX IF NOT EXISTS video_jobs_pending_idx
    ON video_jobs (status, updated_at)
    WHERE status IN ('queued', 'in_progress');

ALTER TABLE request_logs
    ADD COLUMN IF NOT EXISTS usage_anomaly JSONB;
