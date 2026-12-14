-- Versioned Cloudflare Worker deployments, stored artifact metadata, and verified rollback state.

ALTER TABLE app_deployments
    ADD COLUMN IF NOT EXISTS worker_version_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS script_sha256     TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS script_content    TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS rollback_from_id  UUID REFERENCES app_deployments(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS verified_at       TIMESTAMPTZ;

ALTER TABLE app_deployments
    DROP CONSTRAINT IF EXISTS app_deployments_status_check;

ALTER TABLE app_deployments
    ADD CONSTRAINT app_deployments_status_check
    CHECK (status IN ('queued', 'pending', 'running', 'rolling_back', 'active', 'failed', 'rolled_back'));

CREATE UNIQUE INDEX IF NOT EXISTS app_deployments_one_inflight_per_app_idx
    ON app_deployments (app_id)
    WHERE status IN ('running', 'rolling_back');

CREATE INDEX IF NOT EXISTS app_deployments_app_created_idx
    ON app_deployments (app_id, created_at DESC);
