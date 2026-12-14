ALTER TABLE users
    ADD COLUMN IF NOT EXISTS email_verified_at TIMESTAMPTZ;

CREATE TABLE IF NOT EXISTS auth_verification_codes (
    id           UUID PRIMARY KEY,
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id       UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id      UUID REFERENCES users(id) ON DELETE CASCADE,
    email        TEXT NOT NULL,
    purpose      TEXT NOT NULL CHECK (purpose IN ('email_verify', 'password_reset')),
    code_hash    TEXT NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL,
    used_at      TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS auth_verification_codes_lookup_idx
    ON auth_verification_codes (workspace_id, app_id, email, purpose, created_at DESC);

ALTER TABLE credit_packages
    ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW();

ALTER TABLE redemption_codes
    ADD COLUMN IF NOT EXISTS batch_label TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS disabled_at TIMESTAMPTZ;

CREATE TABLE IF NOT EXISTS redemption_code_uses (
    id                 UUID PRIMARY KEY,
    redemption_code_id UUID NOT NULL REFERENCES redemption_codes(id) ON DELETE CASCADE,
    workspace_id       UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id             UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    credit_nano_usd    BIGINT NOT NULL,
    redeemed_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS redemption_code_uses_user_idx
    ON redemption_code_uses (workspace_id, app_id, user_id, redeemed_at DESC);

CREATE INDEX IF NOT EXISTS redemption_code_uses_ws_idx
    ON redemption_code_uses (workspace_id, redeemed_at DESC);
