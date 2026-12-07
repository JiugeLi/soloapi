# SoloAPI Engineering Rules

## Architecture Invariants

- **One Core / One DB / One Gateway / One Ledger**: Keep all core backend logic inside this single Go modular monolith backed by PostgreSQL.
- **Keep Packages Flat & Simple**: Each `internal/<domain>` package has HTTP handlers and domain methods directly over `pgxpool`/`pgx.Tx`. Do not add superfluous Repository/Service/DAO/Adapter wrapper layers.
- **No Cloud Lock-in**: SoloAPI Core must run natively on Linux/Docker + PostgreSQL with zero cloud-provider runtime dependencies. Cloudflare Workers deployment (`internal/deploy`) is strictly an optional outbound target for publishing user Apps.
- **Capabilities & Boundaries**:
  - Core supports `model`, `tool`, `mcp`, `agent`.
  - **Skill** is deferred (not implemented yet).
  - **Workflow** is managed by each App; SoloAPI Core only provides `task` budget holds and `X-SoloAPI-Task-Id` cost attribution.
  - Intelligent model routing is named **`solo-auto`**. **`SoloMux`** is the Workspace user portal (default built-in App per Workspace).
- **Money & Ledger**:
  - `1 USD = 1_000_000_000` integer nano-USD (`BIGINT`). Never use floating point (`REAL`/`DOUBLE`) for money or balances.
  - Every wallet balance change must happen inside a single PostgreSQL transaction locking the wallet row (`SELECT ... FOR UPDATE`), writing an immutable `ledger_entries` row with a unique `idempotency_key`.
- **RBAC & Multi-Tenancy**:
  - Unified `users` scoped by `(workspace_id, app_id, email)`.
  - First bootstrapped user is `system_role = 'owner'`; delegated admins have `system_role = 'admin'` with explicit `system_permissions TEXT[]`.
  - Default Workspace (`is_default = true`) maps to the main domain; custom Workspaces resolve by `custom_domain` (or dev header).
