-- Multi-provider per-model routing strategies, per-route procurement pricing, and upstream wire protocol support

ALTER TABLE capabilities
    ADD COLUMN IF NOT EXISTS routing_strategy TEXT NOT NULL DEFAULT 'priority'
    CHECK (routing_strategy IN ('priority', 'price_first', 'latency_first', 'weighted_rr'));

ALTER TABLE capability_routes
    ADD COLUMN IF NOT EXISTS upstream_protocol TEXT NOT NULL DEFAULT 'auto'
    CHECK (upstream_protocol IN ('auto', 'openai_chat', 'openai_responses', 'anthropic_messages'));

ALTER TABLE capability_routes
    ADD COLUMN IF NOT EXISTS procurement_input_nano_usd BIGINT NOT NULL DEFAULT 0;

ALTER TABLE capability_routes
    ADD COLUMN IF NOT EXISTS procurement_output_nano_usd BIGINT NOT NULL DEFAULT 0;
