-- Pin admission pricing on wallet holds and explicitly record undercollection amounts.

ALTER TABLE wallet_holds
    ADD COLUMN IF NOT EXISTS pinned_pricing           JSONB,
    ADD COLUMN IF NOT EXISTS intended_charge_nano_usd BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS undercollected_nano_usd  BIGINT NOT NULL DEFAULT 0;

ALTER TABLE request_logs
    ADD COLUMN IF NOT EXISTS undercollected_nano_usd  BIGINT NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS wallet_holds_undercollected_idx
    ON wallet_holds (workspace_id, settled_at DESC)
    WHERE undercollected_nano_usd > 0;
