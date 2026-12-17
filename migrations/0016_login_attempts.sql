CREATE TABLE login_attempts (
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    email_hash TEXT NOT NULL,
    attempts INTEGER NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (workspace_id, app_id, email_hash)
);
CREATE INDEX login_attempts_expiry ON login_attempts(expires_at);
