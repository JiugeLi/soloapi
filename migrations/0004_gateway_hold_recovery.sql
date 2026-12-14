ALTER TABLE wallet_holds
    ADD COLUMN api_key_id UUID REFERENCES api_keys(id) ON DELETE SET NULL,
    ADD COLUMN pending_charge_nano_usd BIGINT CHECK (pending_charge_nano_usd >= 0);

CREATE INDEX wallet_holds_key_created_idx
    ON wallet_holds (api_key_id, created_at)
    INCLUDE (id, status, reserved_nano_usd, actual_nano_usd)
    WHERE api_key_id IS NOT NULL;
