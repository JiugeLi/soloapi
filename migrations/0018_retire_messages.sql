-- Keep IDs and historical records. Never reinterpret a Messages route as Chat.
UPDATE providers SET is_enabled = false
WHERE lower(btrim(protocol)) IN ('anthropic', 'anthropic_messages', 'anthropic-messages', 'messages', 'claude');

UPDATE capability_routes SET is_enabled = false
WHERE upstream_protocol = 'anthropic_messages'
   OR upstream_path ~* '(^|/)v1/messages(/count_tokens)?/?([?#].*)?$'
   OR provider_id IN (SELECT id FROM providers WHERE lower(btrim(protocol)) IN
      ('anthropic', 'anthropic_messages', 'anthropic-messages', 'messages', 'claude'));

ALTER TABLE providers ADD CONSTRAINT providers_no_messages
  CHECK (NOT is_enabled OR lower(btrim(protocol)) NOT IN
    ('anthropic', 'anthropic_messages', 'anthropic-messages', 'messages', 'claude'));
ALTER TABLE capability_routes ADD CONSTRAINT routes_no_messages
  CHECK (NOT is_enabled OR (upstream_protocol IN ('auto','openai_chat','openai_responses')
    AND upstream_path !~* '(^|/)v1/messages(/count_tokens)?/?([?#].*)?$'));

UPDATE providers SET config = jsonb_set(config, '{detected_protocols}',
  (config->'detected_protocols') - 'anthropic_messages')
WHERE jsonb_typeof(config->'detected_protocols') = 'array' AND config->'detected_protocols' ? 'anthropic_messages';
