# SoloAPI · Guide for coding agents and contributors

This file applies to the whole repository, regardless of the coding tool. Start with the [product goal and setup](README.md). No previous conversation, private repo or hosted account is required to understand the work.

**Optimize for the second launch.** A developer who has integrated one Agent should be able to sell access to a different App on the same installation without changing Core, copying billing code or weakening tenant isolation. The first launch must be easy enough to repeat.

## Start a session

1. Identify the requested outcome. For a scoped task, solve that task and use the goals below as design constraints. For an open-ended iteration, follow the priority order below. Never assume permission to publish from a local checkout.
2. Check `git status --short --branch`, `git log -5 --oneline`, applicable local instructions and relevant tests. Inspect existing PRs and CI when available. Preserve uncommitted work. On an offline checkout, continue using local evidence and state what could not be checked.
3. Trace one real user action through the current implementation. Identify the App-owned behavior, public contract and persisted effect. Define how to reproduce the problem and what should change before editing.
4. Ship the smallest independently testable improvement in scope. When public instructions and behavior disagree, reproduce the difference and correct the relevant code or documentation. Treat roadmap examples as targets until verified.

## Where to look

| User question | Start here | Evidence to seek |
| --- | --- | --- |
| Can I install and connect? | `cmd/server`, `internal/config`, `deploy`, `cmd/cli` | Fresh setup, health, doctor output, useful errors |
| Who can use this App? | `internal/account`, `internal/auth`, `migrations`, `web` | Allowed and denied operations across tenants |
| Which provider ran and why? | `internal/gateway`, `internal/capability` | Route selection, retries, budgets, final usage |
| What did the customer pay? | `internal/payment`, `internal/billing`, `internal/analytics` | Order, hold, debit, reconciliation and recovery |
| Can I operate a second product? | `cmd/cli`, `web`, `internal/deploy` | Repeatable configuration, isolated access and rollback |

**Decision example.** A document generator needs to reject an empty file. Validate it in the App. If a retry debits a task twice, reproduce and fix that in Core. If the developer cannot understand the debit, improve the public diagnostics. Do not teach Core what a valid presentation looks like.

## Architecture Invariants

- **One Core / One DB / One Gateway / One Ledger**: Keep all core backend logic inside this single Go modular monolith backed by PostgreSQL.
- **Keep Packages Flat & Simple**: Each `internal/<domain>` package has HTTP handlers and domain methods directly over `pgxpool`/`pgx.Tx`. Domain services may own logic. Avoid pass-through layers between handlers, domain logic and pgx.
- **Optional coordination**: Redis (`internal/redisx`) may accelerate shared limits, cache invalidation and cooldowns. Keep single-instance operation working without it. Preserve PostgreSQL authority for authentication, balances and settlement. Test degraded behavior when changing coordination.
- **No Cloud Lock-in**: SoloAPI Core must run natively on Linux/Docker + PostgreSQL with zero cloud-provider runtime dependencies. Cloudflare Workers deployment (`internal/deploy`) is strictly an optional outbound target for publishing user Apps.
- **Capabilities & Boundaries**:
  - Text generation uses only Responses and Chat Completions. Keep gateway routes, probes, streaming adapters and both consoles aligned. Never fall back from a retired Messages route to Chat.
  - Keep model inference separate from Tool, MCP and Agent invocation. Public invocations use POST. Only workspace configuration may select a Tool's upstream HTTP method.
  - Create a capability and its optional initial provider, credentials and route in one transaction. Store full MCP server URLs on providers and HTTP operation paths on routes. Keep secrets in encrypted provider credentials, never capability metadata.
  - Treat provider discovery as a catalog, never a paid entitlement check. Resolve service IDs from the workspace provider inside the binding transaction. Pin individual MCP tool names and media models server-side.
  - Use `httpx.ModelEndpoint` for standard discovery, protocol probes and model requests. API roots can include `/v1` or Gemini's `/v1beta/openai`. Preserve explicit route paths.
  - Legacy media routes may use `kind=tool` with an upstream model. Preserve media pricing units and test image, audio and video routes when changing catalog or route validation.
  - **Skill** is deferred (not implemented yet).
  - **Workflow** is managed by each App; SoloAPI Core only provides `task` budget holds and `X-SoloAPI-Task-Id` cost attribution.
  - Intelligent model routing is named **`solo-auto`**. **`SoloMux`** is the Workspace user portal (default built-in App per Workspace).
- **Money & Ledger**:
  - `1 USD = 1_000_000_000` integer nano-USD (`BIGINT`). Never use floating point (`REAL`/`DOUBLE`) for money or balances.
  - Every wallet balance change must happen inside a single PostgreSQL transaction locking the wallet row (`SELECT ... FOR UPDATE`), writing an immutable `ledger_entries` row with a unique `idempotency_key`.
  - Preserve admission prices, quota grants and holds, undercollection and unknown costs (migrations 0008, 0012, 0015).
  - Grant `billing:manage` only to trusted wallet operators. They control webhook secrets and can sign credits for their Workspace. See [SECURITY.md](SECURITY.md).
- **RBAC & Multi-Tenancy**:
  - Unified `users` scoped by `(workspace_id, app_id, email)`.
  - First bootstrapped user is `system_role = 'owner'`; delegated admins have `system_role = 'admin'` with explicit `system_permissions TEXT[]`.
  - Default Workspace (`is_default = true`) maps to the main domain; custom Workspaces resolve by `custom_domain` (or dev header). Production ignores `X-SoloAPI-Workspace-Slug`. Validate public App selectors with `AppBelongsToWorkspace`.
  - Apply `X-SoloAPI-Admin-Workspace` only after session authentication. Preserve principal identity and check membership and action permissions separately. Keep invitations and roles in `internal/account` and `internal/auth`.
  - At invitation acceptance, recheck owner-transfer authority for owner grants (including new members) and demotions. Preserve the last owner.
  - Public and App Runtime password login must share `Service.Login` and its PostgreSQL limit.

For open-ended work follow the [goals, priorities and autonomous protocol](docs/iteration.md). Treat [dated audits](docs/audit/) as historical leads. Verify against current issues, PRs and tests. Keep run notes in the PR.

### Reference journeys and acceptance

Start with [reference journeys](examples/reference-journeys/README.md). Use a public, deterministic document-generation example inspired by SoloPPT. Run two or more metered calls under one task and validate the artifact in the App. Contrast it with a short, single-request text service. Keep fixtures synthetic and runnable offline where possible. Do not depend on private repositories. Distinguish fixture, sandbox and production evidence.

| Scenario | Evidence required |
| --- | --- |
| Normal task | Authorized user retrieves a valid artifact. Child usage reconciles with the task. Exactly one expected wallet debit occurs. No residual hold remains. |
| Failure, duplicate event or restart | Replay the same operation, including concurrent retries. Verify the documented final state, charge and release exactly once. Preserve consumed costs even when delivery fails. |
| Insufficient funds or concurrent spend | Respect task and key limits. Do not consume another reservation. Verify ledger and wallet invariants against PostgreSQL. |
| Interrupted stream or provider failover | Verify existing settlement semantics with and without reported usage. No duplicated output or debit. Record enough redacted context for diagnosis. |
| Second App | Exercise authorized and denied reads and writes. Updating one App leaves the other usable. |
| Upgrade and removal | Existing clients still work. Disabling an integration leaves historical orders, results subject to retention policy, and ledger evidence intact. |

Keep business delivery, payment and upstream usage as distinct events. Never infer a refund from a failed task or a successful delivery from HTTP 200. Follow the existing settlement contract. Changes to pricing, refund policy or ledger semantics require explicit review and migration tests.

## Verification and handoff

Use the [verification commands](README.md#full-verification-suite) for the affected paths. **Destructive tests**. Go tests (including reference journeys) and browser tests can truncate tables or drop schemas. Set `TEST_DATABASE_URL` explicitly. The smoke script drops and recreates `public` on `SMOKE_DATABASE_URL`. Use separate disposable databases, never development or production. Do not run suites concurrently against one database.

Follow [CI](.github/workflows/ci.yml) for service versions and commands. Check [setup](scripts/setup-env.sh) and [.agents/environment.json](.agents/environment.json) first.

- Backend checks include `gofmt -l .` (empty), `go vet ./...`, `staticcheck ./...` (2025.1.1), `go test -race -p 1 -count=1 ./...` with disposable PostgreSQL and `TEST_REDIS_URL`, and [acceptance smoke](scripts/acceptance-smoke.sh).
- In `web` run `npm run typecheck`, `npm run generate` and `npm run test:e2e`.
- Keep both READMEs aligned per [CONTRIBUTING.md](CONTRIBUTING.md).

A skipped database test cannot establish ledger correctness. A UI screenshot cannot establish isolation. Include a negative case for behavior changes. For documentation-only edits, check links, commands, paths and claims against the current source.

Leave the following evidence in the PR or local report so another agent can continue without chat history. Keep durable behavior in tests and public docs. Never commit secrets, real customer records or a per-run diary.

- **Outcome** — user action and previous failure or friction.
- **Change** — affected contract, files, compatibility and rollback.
- **Proof** — exact commands, observed before/after result, environment, failures and skips.
- **Next** — first remaining unverified step, its reproduction and expected result.

If a different tool reads only README, point it here. Keep these rules tool-neutral and maintain one canonical set of project instructions.
