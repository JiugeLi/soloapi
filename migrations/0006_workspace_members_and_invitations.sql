-- Workspace members updated_at, lookup index, and workspace invitations lifecycle.

ALTER TABLE workspace_members
    ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE INDEX IF NOT EXISTS workspace_members_user_idx
    ON workspace_members (user_id, workspace_id);

CREATE TABLE IF NOT EXISTS workspace_invitations (
    id           UUID PRIMARY KEY,
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    email        TEXT NOT NULL,
    role         TEXT NOT NULL CHECK (role IN ('owner', 'admin', 'member')),
    token_hash   TEXT NOT NULL UNIQUE,
    token_hint   TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'accepted', 'revoked', 'expired')),
    invited_by   UUID REFERENCES users(id) ON DELETE SET NULL,
    accepted_by  UUID REFERENCES users(id) ON DELETE SET NULL,
    expires_at   TIMESTAMPTZ NOT NULL,
    accepted_at  TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS workspace_invitations_ws_status_idx
    ON workspace_invitations (workspace_id, status, created_at DESC);

CREATE INDEX IF NOT EXISTS workspace_invitations_email_status_idx
    ON workspace_invitations (LOWER(email), status);
