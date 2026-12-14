ALTER TABLE quota_grants
    ADD COLUMN IF NOT EXISTS reserved_count INT NOT NULL DEFAULT 0 CHECK (reserved_count >= 0),
    ADD COLUMN IF NOT EXISTS allowed_models TEXT[] NOT NULL DEFAULT '{}'::text[],
    ADD COLUMN IF NOT EXISTS is_active      BOOLEAN NOT NULL DEFAULT true,
    ADD COLUMN IF NOT EXISTS updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW();

CREATE TABLE IF NOT EXISTS quota_holds (
    id              UUID PRIMARY KEY,
    quota_grant_id  UUID NOT NULL REFERENCES quota_grants(id) ON DELETE CASCADE,
    workspace_id    UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id          UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    idempotency_key TEXT NOT NULL UNIQUE,
    status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'settled', 'released')),
    expires_at      TIMESTAMPTZ NOT NULL,
    settled_at      TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS quota_holds_active_idx
    ON quota_holds (quota_grant_id, status)
    WHERE status = 'active';

CREATE TABLE IF NOT EXISTS membership_plans (
    id                      UUID PRIMARY KEY,
    workspace_id            UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id                  UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    slug                    TEXT NOT NULL,
    name                    TEXT NOT NULL,
    description             TEXT NOT NULL DEFAULT '',
    billing_interval        TEXT NOT NULL DEFAULT 'month' CHECK (billing_interval IN ('month', 'year')),
    price_minor             BIGINT NOT NULL CHECK (price_minor > 0),
    currency                TEXT NOT NULL DEFAULT 'USD',
    monthly_credit_nano_usd BIGINT NOT NULL DEFAULT 0 CHECK (monthly_credit_nano_usd >= 0),
    monthly_request_quota   INT NOT NULL DEFAULT 0 CHECK (monthly_request_quota >= 0),
    provider_price_id       TEXT NOT NULL DEFAULT '',
    is_active               BOOLEAN NOT NULL DEFAULT true,
    archived_at             TIMESTAMPTZ,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, app_id, slug)
);

CREATE TABLE IF NOT EXISTS user_subscriptions (
    id                       UUID PRIMARY KEY,
    workspace_id             UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id                   UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id                  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    plan_id                  UUID NOT NULL REFERENCES membership_plans(id),
    payment_account_id       UUID REFERENCES payment_accounts(id) ON DELETE SET NULL,
    provider                 TEXT NOT NULL DEFAULT 'stripe' CHECK (provider IN ('stripe', 'manual')),
    provider_customer_id     TEXT NOT NULL DEFAULT '',
    provider_subscription_id TEXT NOT NULL DEFAULT '',
    status                   TEXT NOT NULL DEFAULT 'incomplete'
                             CHECK (status IN ('incomplete', 'active', 'past_due', 'cancelled')),
    cancel_at_period_end     BOOLEAN NOT NULL DEFAULT false,
    current_period_start     TIMESTAMPTZ,
    current_period_end       TIMESTAMPTZ,
    cancelled_at             TIMESTAMPTZ,
    latest_invoice_id        TEXT NOT NULL DEFAULT '',
    created_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS user_subscriptions_user_idx
    ON user_subscriptions (workspace_id, app_id, user_id, created_at DESC);

CREATE UNIQUE INDEX IF NOT EXISTS user_subscriptions_provider_sub_uniq
    ON user_subscriptions (workspace_id, provider, provider_subscription_id)
    WHERE provider_subscription_id <> '';

CREATE TABLE IF NOT EXISTS subscription_invoices (
    id                  UUID PRIMARY KEY,
    subscription_id     UUID NOT NULL REFERENCES user_subscriptions(id) ON DELETE CASCADE,
    workspace_id        UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id              UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    user_id             UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider            TEXT NOT NULL,
    provider_invoice_id TEXT NOT NULL,
    status              TEXT NOT NULL CHECK (status IN ('paid', 'failed')),
    amount_minor        BIGINT NOT NULL DEFAULT 0,
    currency            TEXT NOT NULL DEFAULT 'USD',
    credited_nano_usd   BIGINT NOT NULL DEFAULT 0,
    quota_grant_id      UUID REFERENCES quota_grants(id) ON DELETE SET NULL,
    period_start        TIMESTAMPTZ,
    period_end          TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, provider, provider_invoice_id)
);
