-- Persist the runtime token hash bound into each deployed Worker version so a failed
-- deployment never invalidates the live App and a verified rollback restores the token
-- that the re-activated version already carries in its bindings.
ALTER TABLE app_deployments
    ADD COLUMN IF NOT EXISTS runtime_token_hash TEXT NOT NULL DEFAULT '';
