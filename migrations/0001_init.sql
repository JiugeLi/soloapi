-- SoloAPI Core PostgreSQL Schema (v1)
-- Money invariant: 1 USD = 1,000,000,000 nano-USD (BIGINT, never float).
-- Timestamps: TIMESTAMPTZ everywhere.

CREATE TABLE workspaces (
    id              UUID PRIMARY KEY,
    slug            TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL,
    is_default      BOOLEAN NOT NULL DEFAULT false,
    custom_domain   TEXT UNIQUE,
    solomux_config  JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Guarantee at most one default workspace mapped to the main domain.
CREATE UNIQUE INDEX workspaces_single_default_idx ON workspaces (is_default) WHERE is_default = true;

CREATE TABLE apps (
    id                  UUID PRIMARY KEY,
    workspace_id        UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    slug                TEXT NOT NULL,
    name                TEXT NOT NULL,
    kind                TEXT NOT NULL CHECK (kind IN ('solomux', 'app')),
    is_default          BOOLEAN NOT NULL DEFAULT false,
    runtime_token_hash  TEXT,
    settings            JSONB NOT NULL DEFAULT '{}'::jsonb,
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, slug)
);

-- Each workspace has one built-in default SoloMux app.
CREATE UNIQUE INDEX apps_single_default_per_workspace_idx ON apps (workspace_id) WHERE is_default = true;

-- Unified user table: serves SoloMux portal users, App end-users, and system owner/admins.
CREATE TABLE users (
    id                  UUID PRIMARY KEY,
    workspace_id        UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id              UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    email               TEXT NOT NULL,
    password_hash       TEXT NOT NULL,
    display_name        TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    system_role         TEXT NOT NULL DEFAULT 'user' CHECK (system_role IN ('owner', 'admin', 'user')),
    system_permissions  TEXT[] NOT NULL DEFAULT '{}'::text[],
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, app_id, email)
);

CREATE INDEX users_workspace_app_idx ON users (workspace_id, app_id, created_at DESC);

CREATE TABLE workspace_members (
    workspace_id  UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role          TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'admin', 'member')),
    permissions   TEXT[] NOT NULL DEFAULT '{}'::text[],
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, user_id)
);

CREATE TABLE auth_sessions (
    id            UUID PRIMARY KEY,
    token_hash    TEXT NOT NULL UNIQUE,
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    workspace_id  UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id        UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    expires_at    TIMESTAMPTZ NOT NULL,
    revoked_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX auth_sessions_user_idx ON auth_sessions (user_id, expires_at DESC);

CREATE TABLE api_keys (
    id                   UUID PRIMARY KEY,
    workspace_id         UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id               UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id              UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name                 TEXT NOT NULL,
    key_prefix           TEXT NOT NULL,
    key_hash             TEXT NOT NULL UNIQUE,
    scopes               TEXT[] NOT NULL DEFAULT ARRAY['gateway:invoke']::text[],
    daily_limit_nano_usd BIGINT,
    rpm_limit            INT,
    is_active            BOOLEAN NOT NULL DEFAULT true,
    revoked_at           TIMESTAMPTZ,
    last_used_at         TIMESTAMPTZ,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX api_keys_user_idx ON api_keys (user_id, is_active);

-- Unified Providers & Capabilities (Model, Tool, MCP, Agent; Skill deferred)
CREATE TABLE providers (
    id            UUID PRIMARY KEY,
    workspace_id  UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    slug          TEXT NOT NULL,
    name          TEXT NOT NULL,
    protocol      TEXT NOT NULL,
    base_url      TEXT NOT NULL,
    is_enabled    BOOLEAN NOT NULL DEFAULT true,
    health_status TEXT NOT NULL DEFAULT 'healthy' CHECK (health_status IN ('healthy', 'degraded', 'cooldown')),
    cooldown_until TIMESTAMPTZ,
    config        JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, slug)
);

CREATE TABLE provider_credentials (
    id                UUID PRIMARY KEY,
    provider_id       UUID NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    workspace_id      UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name              TEXT NOT NULL DEFAULT 'default',
    encrypted_secret  BYTEA NOT NULL,
    nonce             BYTEA NOT NULL,
    is_active         BOOLEAN NOT NULL DEFAULT true,
    weight            INT NOT NULL DEFAULT 100,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE capabilities (
    id                     UUID PRIMARY KEY,
    workspace_id           UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind                   TEXT NOT NULL CHECK (kind IN ('model', 'tool', 'mcp', 'agent')),
    slug                   TEXT NOT NULL,
    name                   TEXT NOT NULL,
    description            TEXT NOT NULL DEFAULT '',
    pricing_unit           TEXT NOT NULL DEFAULT 'token' CHECK (pricing_unit IN ('token', 'request', 'image', 'second', 'minute', 'page')),
    input_price_nano_usd   BIGINT NOT NULL DEFAULT 0,
    output_price_nano_usd  BIGINT NOT NULL DEFAULT 0,
    unit_price_nano_usd    BIGINT NOT NULL DEFAULT 0,
    procurement_nano_usd   BIGINT NOT NULL DEFAULT 0,
    solo_auto_tier         INT CHECK (solo_auto_tier BETWEEN 0 AND 3),
    is_enabled             BOOLEAN NOT NULL DEFAULT true,
    metadata               JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, kind, slug)
);

CREATE TABLE capability_routes (
    id             UUID PRIMARY KEY,
    capability_id  UUID NOT NULL REFERENCES capabilities(id) ON DELETE CASCADE,
    provider_id    UUID NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    upstream_model TEXT NOT NULL DEFAULT '',
    upstream_path  TEXT NOT NULL DEFAULT '',
    priority       INT NOT NULL DEFAULT 100,
    weight         INT NOT NULL DEFAULT 100,
    is_enabled     BOOLEAN NOT NULL DEFAULT true,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (capability_id, provider_id, upstream_model)
);

CREATE TABLE app_capability_bindings (
    id                   UUID PRIMARY KEY,
    app_id               UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    capability_id        UUID NOT NULL REFERENCES capabilities(id) ON DELETE CASCADE,
    is_allowed           BOOLEAN NOT NULL DEFAULT true,
    rpm_limit            INT,
    price_override       JSONB,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (app_id, capability_id)
);

-- Authoritative Accounting & Billing (One Ledger)
CREATE TABLE wallets (
    id                 UUID PRIMARY KEY,
    workspace_id       UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id             UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    balance_nano_usd   BIGINT NOT NULL DEFAULT 0,
    reserved_nano_usd  BIGINT NOT NULL DEFAULT 0 CHECK (reserved_nano_usd >= 0),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, app_id, user_id)
);

CREATE TABLE wallet_holds (
    id                 UUID PRIMARY KEY,
    wallet_id          UUID NOT NULL REFERENCES wallets(id) ON DELETE CASCADE,
    workspace_id       UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id             UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    hold_type          TEXT NOT NULL CHECK (hold_type IN ('request', 'task')),
    idempotency_key    TEXT NOT NULL UNIQUE,
    reserved_nano_usd  BIGINT NOT NULL CHECK (reserved_nano_usd >= 0),
    consumed_nano_usd  BIGINT NOT NULL DEFAULT 0 CHECK (consumed_nano_usd >= 0),
    actual_nano_usd    BIGINT NOT NULL DEFAULT 0,
    status             TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'settling', 'settled', 'released')),
    expires_at         TIMESTAMPTZ NOT NULL,
    settled_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX wallet_holds_active_expires_idx
    ON wallet_holds (expires_at)
    WHERE status IN ('active', 'settling');

CREATE TABLE ledger_entries (
    id                      UUID PRIMARY KEY,
    wallet_id               UUID NOT NULL REFERENCES wallets(id) ON DELETE CASCADE,
    workspace_id            UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id                  UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id                 UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    entry_type              TEXT NOT NULL CHECK (entry_type IN ('recharge', 'redeem', 'admin_credit', 'settle', 'refund', 'adjustment')),
    amount_nano_usd         BIGINT NOT NULL,
    balance_after_nano_usd  BIGINT NOT NULL,
    idempotency_key         TEXT NOT NULL UNIQUE,
    reference_type          TEXT NOT NULL DEFAULT '',
    reference_id            TEXT NOT NULL DEFAULT '',
    metadata                JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX ledger_entries_wallet_created_idx
    ON ledger_entries (wallet_id, created_at DESC, id DESC);

CREATE TABLE usage_records (
    id                 UUID PRIMARY KEY,
    hold_id            UUID REFERENCES wallet_holds(id) ON DELETE SET NULL,
    workspace_id       UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id             UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    capability_kind    TEXT NOT NULL,
    capability_slug    TEXT NOT NULL,
    request_id         TEXT NOT NULL,
    charge_nano_usd    BIGINT NOT NULL DEFAULT 0,
    cost_nano_usd      BIGINT NOT NULL DEFAULT 0,
    units              JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX usage_records_hold_idx ON usage_records (hold_id) WHERE hold_id IS NOT NULL;

CREATE TABLE quota_grants (
    id            UUID PRIMARY KEY,
    workspace_id  UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id        UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    limit_count   INT NOT NULL CHECK (limit_count > 0),
    used_count    INT NOT NULL DEFAULT 0 CHECK (used_count >= 0),
    expires_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE credit_packages (
    id               UUID PRIMARY KEY,
    workspace_id     UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id           UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    credit_nano_usd  BIGINT NOT NULL CHECK (credit_nano_usd > 0),
    price_minor      BIGINT NOT NULL CHECK (price_minor > 0),
    currency         TEXT NOT NULL DEFAULT 'USD',
    is_active        BOOLEAN NOT NULL DEFAULT true,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE redemption_codes (
    id               UUID PRIMARY KEY,
    workspace_id     UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id           UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    code_hash        TEXT NOT NULL UNIQUE,
    code_hint        TEXT NOT NULL,
    credit_nano_usd  BIGINT NOT NULL CHECK (credit_nano_usd > 0),
    max_uses         INT NOT NULL DEFAULT 1 CHECK (max_uses > 0),
    used_count       INT NOT NULL DEFAULT 0 CHECK (used_count >= 0),
    expires_at       TIMESTAMPTZ,
    is_active        BOOLEAN NOT NULL DEFAULT true,
    created_by       UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE payment_accounts (
    id                UUID PRIMARY KEY,
    workspace_id      UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    provider          TEXT NOT NULL CHECK (provider IN ('stripe', 'wechat', 'manual')),
    name              TEXT NOT NULL,
    encrypted_config  BYTEA NOT NULL,
    nonce             BYTEA NOT NULL,
    is_active         BOOLEAN NOT NULL DEFAULT true,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE recharge_orders (
    id                  UUID PRIMARY KEY,
    workspace_id        UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id              UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id             UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    package_id          UUID REFERENCES credit_packages(id) ON DELETE SET NULL,
    payment_account_id  UUID REFERENCES payment_accounts(id) ON DELETE SET NULL,
    provider            TEXT NOT NULL,
    credit_nano_usd     BIGINT NOT NULL CHECK (credit_nano_usd > 0),
    price_minor         BIGINT NOT NULL CHECK (price_minor >= 0),
    currency            TEXT NOT NULL DEFAULT 'USD',
    status              TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'paid', 'cancelled', 'refunded')),
    external_order_id   TEXT NOT NULL DEFAULT '',
    paid_at             TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX recharge_orders_ops_idx ON recharge_orders (workspace_id, app_id, status, created_at DESC);

CREATE TABLE payment_events (
    id                  UUID PRIMARY KEY,
    payment_account_id  UUID NOT NULL REFERENCES payment_accounts(id) ON DELETE CASCADE,
    provider            TEXT NOT NULL,
    external_event_id   TEXT NOT NULL,
    order_id            UUID REFERENCES recharge_orders(id) ON DELETE SET NULL,
    payload             JSONB NOT NULL DEFAULT '{}'::jsonb,
    processed_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (payment_account_id, provider, external_event_id)
);

-- Optional Cloudflare Workers Deployment for User Apps
CREATE TABLE deploy_integrations (
    id                UUID PRIMARY KEY,
    workspace_id      UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    provider          TEXT NOT NULL DEFAULT 'cloudflare' CHECK (provider IN ('cloudflare')),
    account_id        TEXT NOT NULL,
    encrypted_token   BYTEA NOT NULL,
    nonce             BYTEA NOT NULL,
    is_active         BOOLEAN NOT NULL DEFAULT true,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, provider, account_id)
);

CREATE TABLE app_deployments (
    id              UUID PRIMARY KEY,
    app_id          UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    workspace_id    UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    integration_id  UUID REFERENCES deploy_integrations(id) ON DELETE SET NULL,
    worker_name     TEXT NOT NULL,
    custom_domain   TEXT NOT NULL DEFAULT '',
    deployed_url    TEXT NOT NULL DEFAULT '',
    version_tag     TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'active', 'failed', 'rolled_back')),
    steps_log       JSONB NOT NULL DEFAULT '[]'::jsonb,
    error_message   TEXT NOT NULL DEFAULT '',
    created_by      UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Request Logs & Operational Analytics
CREATE TABLE request_logs (
    id                UUID PRIMARY KEY,
    request_id        TEXT NOT NULL UNIQUE,
    workspace_id      UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id            UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id           UUID REFERENCES users(id) ON DELETE SET NULL,
    api_key_id        UUID REFERENCES api_keys(id) ON DELETE SET NULL,
    task_id           TEXT NOT NULL DEFAULT '',
    capability_kind   TEXT NOT NULL,
    capability_slug   TEXT NOT NULL,
    provider_slug     TEXT NOT NULL DEFAULT '',
    status_code       INT NOT NULL,
    latency_ms        INT NOT NULL DEFAULT 0,
    ttfb_ms           INT NOT NULL DEFAULT 0,
    input_tokens      INT NOT NULL DEFAULT 0,
    output_tokens     INT NOT NULL DEFAULT 0,
    charge_nano_usd   BIGINT NOT NULL DEFAULT 0,
    cost_nano_usd     BIGINT NOT NULL DEFAULT 0,
    profit_nano_usd   BIGINT NOT NULL DEFAULT 0,
    error_message     TEXT NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX request_logs_ws_app_created_idx ON request_logs (workspace_id, app_id, created_at DESC);
CREATE INDEX request_logs_api_key_created_idx ON request_logs (api_key_id, created_at DESC) WHERE api_key_id IS NOT NULL;

CREATE TABLE usage_hourly_rollups (
    bucket_hour      TIMESTAMPTZ NOT NULL,
    workspace_id     UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id           UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    capability_kind  TEXT NOT NULL,
    request_count    BIGINT NOT NULL DEFAULT 0,
    error_count      BIGINT NOT NULL DEFAULT 0,
    charge_nano_usd  BIGINT NOT NULL DEFAULT 0,
    cost_nano_usd    BIGINT NOT NULL DEFAULT 0,
    profit_nano_usd  BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (bucket_hour, workspace_id, app_id, capability_kind)
);
