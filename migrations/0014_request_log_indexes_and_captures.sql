-- OBS-02: Composite indexes for server-side request log filtering/pagination and opt-in redacted session captures.

CREATE INDEX IF NOT EXISTS request_logs_ws_created_id_idx
    ON request_logs (workspace_id, created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS request_logs_ws_provider_created_idx
    ON request_logs (workspace_id, provider_slug, created_at DESC);

CREATE INDEX IF NOT EXISTS request_logs_ws_cap_created_idx
    ON request_logs (workspace_id, capability_slug, created_at DESC);

CREATE INDEX IF NOT EXISTS request_logs_ws_status_created_idx
    ON request_logs (workspace_id, status_code, created_at DESC);

CREATE INDEX IF NOT EXISTS request_logs_ws_user_created_idx
    ON request_logs (workspace_id, user_id, created_at DESC)
    WHERE user_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS request_logs_ws_task_idx
    ON request_logs (workspace_id, task_id)
    WHERE task_id <> '';

CREATE TABLE IF NOT EXISTS request_session_captures (
    id               UUID PRIMARY KEY,
    request_id       TEXT NOT NULL UNIQUE,
    workspace_id     UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id           UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id          UUID REFERENCES users(id) ON DELETE SET NULL,
    protocol         TEXT NOT NULL DEFAULT '',
    request_headers  JSONB NOT NULL DEFAULT '{}'::jsonb,
    request_body     TEXT NOT NULL DEFAULT '',
    response_headers JSONB NOT NULL DEFAULT '{}'::jsonb,
    response_body    TEXT NOT NULL DEFAULT '',
    expires_at       TIMESTAMPTZ NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS request_session_captures_ws_created_idx
    ON request_session_captures (workspace_id, created_at DESC);

CREATE INDEX IF NOT EXISTS request_session_captures_expires_idx
    ON request_session_captures (expires_at);
