ALTER TABLE api_keys
    ADD COLUMN IF NOT EXISTS expires_at     TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS allowed_models TEXT[] NOT NULL DEFAULT '{}'::text[];

CREATE INDEX IF NOT EXISTS api_keys_active_expires_idx
    ON api_keys (workspace_id, app_id, user_id)
    WHERE revoked_at IS NULL AND is_active = true;
