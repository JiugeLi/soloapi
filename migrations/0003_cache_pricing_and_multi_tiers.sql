-- 4-part token pricing (input, output, cache_read, cache_write) and multi-tier solo_auto_tiers assignment

ALTER TABLE capabilities
    ADD COLUMN IF NOT EXISTS cache_read_price_nano_usd BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cache_write_price_nano_usd BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS solo_auto_tiers INT[] NOT NULL DEFAULT '{}'::int[];

UPDATE capabilities
SET solo_auto_tiers = ARRAY[solo_auto_tier]
WHERE solo_auto_tier IS NOT NULL
  AND cardinality(solo_auto_tiers) = 0;

ALTER TABLE capability_routes
    ADD COLUMN IF NOT EXISTS procurement_cache_read_nano_usd BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS procurement_cache_write_nano_usd BIGINT NOT NULL DEFAULT 0;
