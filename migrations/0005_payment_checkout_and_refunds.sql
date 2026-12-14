-- PAY-01 & PAY-02: Online Checkout, Payment Account Revisions/Merchants, Order Lifecycle, and Two-Phase Provider Refunds

ALTER TABLE payment_accounts
    ADD COLUMN IF NOT EXISTS webhook_account_id TEXT,
    ADD COLUMN IF NOT EXISTS merchant_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'retired')),
    ADD COLUMN IF NOT EXISTS public_config JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

UPDATE payment_accounts
SET webhook_account_id = id::text
WHERE webhook_account_id IS NULL OR webhook_account_id = '';

UPDATE payment_accounts
SET status = CASE WHEN is_active THEN 'active' ELSE 'disabled' END
WHERE status = 'active' AND is_active = false;

ALTER TABLE payment_accounts
    ALTER COLUMN webhook_account_id SET NOT NULL;

CREATE INDEX IF NOT EXISTS payment_accounts_webhook_idx
    ON payment_accounts (webhook_account_id, provider, created_at DESC);

CREATE INDEX IF NOT EXISTS payment_accounts_ws_provider_active_idx
    ON payment_accounts (workspace_id, provider, is_active, created_at DESC);

DO $$
DECLARE
    cname TEXT;
BEGIN
    SELECT conname INTO cname
    FROM pg_constraint
    WHERE conrelid = 'recharge_orders'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%status%'
      AND pg_get_constraintdef(oid) LIKE '%cancelled%';
    IF cname IS NOT NULL THEN
        EXECUTE format('ALTER TABLE recharge_orders DROP CONSTRAINT %I', cname);
    END IF;
END $$;

ALTER TABLE recharge_orders
    ADD CONSTRAINT recharge_orders_status_check
    CHECK (status IN ('pending', 'paid', 'cancelled', 'expired', 'failed', 'refunded'));

ALTER TABLE recharge_orders
    ADD COLUMN IF NOT EXISTS order_no TEXT,
    ADD COLUMN IF NOT EXISTS merchant_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS package_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS checkout_session_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS payment_intent_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS checkout_url TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS client_idempotency_key TEXT,
    ADD COLUMN IF NOT EXISTS refunded_minor BIGINT NOT NULL DEFAULT 0 CHECK (refunded_minor >= 0),
    ADD COLUMN IF NOT EXISTS refund_status TEXT NOT NULL DEFAULT 'none' CHECK (refund_status IN ('none', 'pending', 'partial', 'confirmed', 'failed')),
    ADD COLUMN IF NOT EXISTS refund_error TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS cancelled_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS refunded_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ADD COLUMN IF NOT EXISTS metadata JSONB NOT NULL DEFAULT '{}'::jsonb;

UPDATE recharge_orders
SET order_no = 'ORD-' || UPPER(REPLACE(id::text, '-', ''))
WHERE order_no IS NULL OR order_no = '';

UPDATE recharge_orders
SET expires_at = created_at + INTERVAL '30 minutes'
WHERE expires_at IS NULL AND status = 'pending';

UPDATE recharge_orders
SET refunded_minor = price_minor,
    refund_status = 'confirmed',
    refunded_at = COALESCE(refunded_at, paid_at, created_at)
WHERE status = 'refunded' AND refunded_minor = 0;

ALTER TABLE recharge_orders
    ALTER COLUMN order_no SET NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS recharge_orders_order_no_idx
    ON recharge_orders (order_no);

CREATE UNIQUE INDEX IF NOT EXISTS recharge_orders_client_idem_idx
    ON recharge_orders (workspace_id, app_id, user_id, client_idempotency_key)
    WHERE client_idempotency_key IS NOT NULL AND client_idempotency_key <> '';

CREATE UNIQUE INDEX IF NOT EXISTS recharge_orders_acct_session_idx
    ON recharge_orders (payment_account_id, checkout_session_id)
    WHERE payment_account_id IS NOT NULL AND checkout_session_id <> '';

CREATE INDEX IF NOT EXISTS recharge_orders_pending_expires_idx
    ON recharge_orders (expires_at)
    WHERE status = 'pending' AND expires_at IS NOT NULL;

ALTER TABLE payment_events
    ADD COLUMN IF NOT EXISTS event_type TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'applied' CHECK (status IN ('received', 'applied', 'ignored', 'failed')),
    ADD COLUMN IF NOT EXISTS error_message TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS checkout_session_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS payment_intent_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS refund_id TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS amount_minor BIGINT,
    ADD COLUMN IF NOT EXISTS currency TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS applied_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS payment_events_order_idx
    ON payment_events (order_id, processed_at DESC)
    WHERE order_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS payment_refunds (
    id                   UUID PRIMARY KEY,
    order_id             UUID NOT NULL REFERENCES recharge_orders(id) ON DELETE CASCADE,
    workspace_id         UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    app_id               UUID NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
    payment_account_id   UUID REFERENCES payment_accounts(id) ON DELETE SET NULL,
    provider             TEXT NOT NULL,
    merchant_id          TEXT NOT NULL DEFAULT '',
    operation_key        TEXT NOT NULL UNIQUE,
    provider_refund_id   TEXT NOT NULL DEFAULT '',
    amount_minor         BIGINT NOT NULL CHECK (amount_minor > 0),
    currency             TEXT NOT NULL DEFAULT 'USD',
    credit_reversal_nano BIGINT NOT NULL DEFAULT 0 CHECK (credit_reversal_nano >= 0),
    status               TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'confirmed', 'failed')),
    reason               TEXT NOT NULL DEFAULT '',
    error_message        TEXT NOT NULL DEFAULT '',
    actor_user_id        UUID REFERENCES users(id) ON DELETE SET NULL,
    ledger_applied       BOOLEAN NOT NULL DEFAULT false,
    provider_payload     JSONB NOT NULL DEFAULT '{}'::jsonb,
    confirmed_at         TIMESTAMPTZ,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS payment_refunds_provider_refund_idx
    ON payment_refunds (provider, provider_refund_id)
    WHERE provider_refund_id <> '';

CREATE INDEX IF NOT EXISTS payment_refunds_order_idx
    ON payment_refunds (order_id, created_at DESC);

CREATE INDEX IF NOT EXISTS payment_refunds_unresolved_idx
    ON payment_refunds (workspace_id, status, created_at DESC)
    WHERE status IN ('pending', 'failed') OR (status = 'confirmed' AND ledger_applied = false);
