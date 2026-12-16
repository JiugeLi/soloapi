-- Distinguish a priced upstream cost from a recorded zero whose procurement price is unknown.

ALTER TABLE request_logs
    ADD COLUMN IF NOT EXISTS cost_known BOOLEAN NOT NULL DEFAULT false;

-- Historical rows with a non-zero cost were priced; zero-cost rows stay unknown
-- because the migration cannot tell "free" from "price not configured".
UPDATE request_logs SET cost_known = true WHERE cost_nano_usd > 0 AND NOT cost_known;

ALTER TABLE usage_hourly_rollups
    ADD COLUMN IF NOT EXISTS unknown_cost_requests BIGINT NOT NULL DEFAULT 0;

ALTER TABLE video_jobs
    ADD COLUMN IF NOT EXISTS cost_known BOOLEAN NOT NULL DEFAULT false;

UPDATE video_jobs SET cost_known = true WHERE cost_nano_usd > 0 AND NOT cost_known;
