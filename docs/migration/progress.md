# SoloAPI Migration & Feature Parity Progress

- **Target Repository (`JiugeLi/soloapi`)**: `ea654653f45830bb3fad08db5aebece714ba1fc5` (`origin/main`)
- **Reference Repository (`JiugeLi/soloapi-cloud`)**: `9401f1c088be967f2f316679ca32630b2abec46a` (read-only)
- **Feature Branch**: `feat/soloapi-feature-parity` (worktree `/home/jiuge/JiugeCode/SoloApi/soloapi-parity`)

## Baseline Verification (`ea654653f45830bb3fad08db5aebece714ba1fc5`)
- **Go**: `go version go1.24.4 linux/amd64`
- **`go vet ./...`**: passed (exit 0)
- **`TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`**:
  - `cmd/cli`: pass (`1.022s`)
  - `cmd/server`: pass (`2.188s`)
  - `internal/account`: pass (`4.616s`)
  - `internal/billing`: pass (`2.126s`)
  - `internal/deploy`: pass (`2.974s`)
  - `internal/gateway`: pass (`10.515s`)
  - `internal/gateway/protocol`: pass (`1.023s`)
  - `internal/payment`: pass (`2.926s`)
  - Pre-existing packages without test files: `internal/analytics`, `internal/auth`, `internal/capability`, `internal/config`, `internal/crypto`, `internal/db`, `internal/httpx`, `migrations`
- **Web (`v22.23.5`)**:
  - `npm ci`: passed (677 packages)
  - `npm run typecheck`: passed (`8.35s`)
  - `npm run generate`: passed (`12.6s`, 22 static routes prerendered)

## Completed IDs
- **PAY-01 (`PAY-01a..f`)** — Verified against local PostgreSQL `soloapi_test` + local Stripe/WeChat HTTP/crypto fixtures (`go vet ./...`, `go test -race -p 1 -count=1 ./...`, `cd web && npm run typecheck && npm run generate`).
- **PAY-02 (`PAY-02a..f`)** — Verified against local PostgreSQL `soloapi_test` + local Stripe/WeChat HTTP/crypto fixtures (`go vet ./...`, `go test -race -p 1 -count=1 ./...`, `cd web && npm run typecheck && npm run generate`).
- **TEN-01 (`TEN-01a..e`)** — Verified against local PostgreSQL `soloapi_test` and headless Chrome Playwright E2E (`migrations/0006`, `internal/account/members.go`, `internal/auth/workspace_rbac.go`, `internal/account/tenancy_test.go`, `web/app/composables/useSoloApi.ts`, `web/app/layouts/admin.vue`, `scripts/test-browser-e2e.mjs`: two-workspace, multi-role RBAC + per-tab `sessionStorage` two-tab isolation verified across reload).
- **DEP-01 (`DEP-01a..c`)** — Verified against local PostgreSQL `soloapi_test` + mock Cloudflare `/versions` & `/deployments` HTTP fixture with `/live/{workerName}` (`A -> B -> A`, provider 503 failure & retry, invalid/cross-workspace/already-active rejection, concurrent rollback 409 guard).
- **LED-01 (`LED-01a..d`)** — Verified against local PostgreSQL `soloapi_test` (`migrations/0008`, `PricingSnapshot` pinned at admission on `wallet_holds`, explicit `intended_charge_nano_usd` & `undercollected_nano_usd` across `wallet_holds`/`ledger_entries`/`request_logs`, fixed cache & integer rounding examples, concurrent duplicate task settlement, and restart recovery).
- **GW-01 (`GW-01a..e`)** — Verified against local PostgreSQL `soloapi_test` (`migrations/0009`, `/v1/messages/count_tokens`, `/v1/images/{generations,edits}`, `/v1/audio/{speech,transcriptions}`, durable `/v1/videos` lifecycle + restart reconciliation, multipart 413 limits, and independent Tool/MCP/Agent contracts).
- **GW-02 (`GW-02a..e`)** — Verified against local PostgreSQL `soloapi_test` (`internal/gateway/{compaction,affinity,selector,gateway,routing_safety_test}.go`, `internal/analytics/analytics.go`: configurable <=272k input token limit, optional context compaction preserving tool-call/tool-result pairs with fallback, anomalous usage capping & `usage_anomaly` audit trace, named `solo-auto-<slug>` routing profiles, seeded session/cache affinity, stuck-loop escalation, simulator/live parity, and no retry after stream headers).
- **OPS-01 (`OPS-01a..d`)** — Verified against local PostgreSQL `soloapi_test` (`migrations/0010_api_key_lifecycle_and_pricing.sql`, `internal/capability/`, `internal/auth/`, `internal/gateway/`, `web/app/pages/{admin/providers.vue,portal/keys.vue}`: manual provider cooldown reset + probe recovery + secret masking, immediate capability pricing edits + per-app `price_override` & allow/deny bindings, API key patch/rotate/`expires_at`/`allowed_models` enforcement, and multi-instance immediate revocation/disablement).
- **OPS-02a..d** — Verified against local PostgreSQL `soloapi_test` (`migrations/0011_accounts_commerce_and_redemptions.sql`: rate-limited single-use email verification & password reset revoking prior sessions, active session management, user status disable/enable, non-destructive `solomux_config` merge & gateway `default_model` resolution, credit package edit/soft-archive preserving historical order snapshots, bulk redemption codes, disable/expiry, and admin/user redemption history).
- **OPS-02e** — Verified against local PostgreSQL `soloapi_test` (`migrations/0012_quotas_memberships_and_subscriptions.sql`: quota grant reserve/settle/release integrated in gateway dispatcher & stale quota hold reclamation, membership plans, Stripe/manual subscriptions, renewal, cancel/resume, overdue `past_due`, duplicate invoice deduplication, and active/past_due purchase blocks).
- **OPS-03 (`OPS-03a..c`)** — Verified against local PostgreSQL `soloapi_test` (`internal/account/handler.go`, `internal/account/sample_app_test.go`, `web/app/pages/admin/workspaces.vue`, `cmd/cli/main.go`, `cmd/cli/main_test.go`: app update/enable/disable, runtime token issuance & rotation invalidating old tokens, E2E sample app user registration -> credit -> reserve/settle/release -> gateway attribution -> disable block, and full CLI parity across text/image/audio/video/auth/product/ops).
- **OBS-01 (`OBS-01a..c`)** — Verified against local PostgreSQL `soloapi_test` (`migrations/0013_analytics_rollups_and_outbox.sql`, `internal/analytics/{analytics,rollups,analytics_test}.go`, `internal/account/handler.go`, `cmd/server/main.go`, `web/app/pages/admin/index.vue`: durable synchronous overflow + `request_log_outbox` replay with zero drops under saturation, idempotent `usage_hourly_rollups` rebuild reconciled against settled `ledger_entries`, and separated multi-currency gross/refund/net revenue reporting with documented formulas).
- **OBS-02 (`OBS-02a..d`)** — Verified against local PostgreSQL `soloapi_test` and headless Chrome Playwright E2E (`migrations/0014_request_log_indexes_and_captures.sql`, `internal/analytics/{logs_query,capture,logs_capture_test}.go`, `internal/gateway/{gateway,settings}.go`, `web/app/pages/{admin/logs,portal/logs,admin/settings}.vue`, `scripts/test-browser-e2e.mjs`: composite indexes, server-side filters/pagination past 200 rows, redacted tenant-scoped CSV/JSONL exports, opt-in session capture off by default with redaction/retention/permissions, and out-of-order search guard verified in Playwright).
- **RED-01 (`RED-01a..c`)** — Verified against local PostgreSQL `soloapi_test` and in-process RESP2 Redis test server (`internal/redisx/{client,testserver,redisx_test}.go`, `internal/config/config.go`, `internal/gateway/{ratelimit,gateway,redis_test}.go`, `internal/capability/capability.go`, `cmd/server/main.go`, `deploy/docker-compose.yml`, `.env.example`: optional `REDIS_URL`, single-instance fallback without Redis, two-instance atomic RPM rate limiting, cross-instance cache epoch invalidation & provider cooldown sync, strict PostgreSQL-authoritative API key revocation and hard daily spend caps during Redis outage, and seamless recovery on Redis restart).
- **UI-01 (`UI-01a..c`)** — Verified against compiled `soloapi-server`, PostgreSQL `soloapi_test`, and headless Chrome Playwright E2E (`web/app/layouts/{admin,portal}.vue`, `web/app/pages/{index,admin/deploy,admin/users,admin/logs,portal/logs}.vue`, `scripts/test-browser-e2e.mjs`, `web/package.json`, `.github/workflows/ci.yml`, `README.md`: all admin/portal screens backed by real endpoints, loading/empty/error states, 1440px desktop & 390px mobile drawer navigation, refresh/deep-link/history back-forward, EN/ZH toggle, zero console `pageerror` or 5xx responses).

### Matrix Counts
- **Verified**: 59 (`PAY-01a..f`, `PAY-02a..f`, `TEN-01a..e`, `DEP-01a..c`, `LED-01a..d`, `GW-01a..e`, `GW-02a..e`, `OPS-01a..d`, `OPS-02a..e`, `OPS-03a..c`, `OBS-01a..c`, `OBS-02a..d`, `RED-01a..c`, `UI-01a..c`)
- **Implemented, verification pending**: 0
- **Open**: 0
- **Blocked**: 0
- **Excluded with reason**: 8 (`EXCL-01..08`)

## Verification Log
### Final Suite — UI-01, TEN-01e, OBS-02d & Full End-to-End Check
- `go version`: `go version go1.24.4 linux/amd64`
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.039s`)
  - `cmd/server`: pass (`2.242s`)
  - `internal/account`: pass (`16.515s`)
  - `internal/analytics`: pass (`5.771s`)
  - `internal/auth`: pass (`7.869s`)
  - `internal/billing`: pass (`4.522s`)
  - `internal/capability`: pass (`3.995s`)
  - `internal/deploy`: pass (`6.534s`)
  - `internal/gateway`: pass (`31.364s`)
  - `internal/gateway/protocol`: pass (`1.022s`)
  - `internal/payment`: pass (`14.550s`)
  - `internal/redisx`: pass (`1.019s`)
  - Packages without test files (utilities / embedded SQL / HTTP helpers / struct config): `internal/config`, `internal/crypto`, `internal/db`, `internal/httpx`, `migrations`
- `cd web && npm run typecheck && npm run generate`: passed (`9.01s` typecheck, `8.03s` generate, 22 routes)
- `cd web && TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" npm run test:e2e`: passed (`scripts/test-browser-e2e.mjs`: setup, 1440px desktop & 390px mobile, refresh/deep-links/history, EN/ZH toggle, `TEN-01e` two-tab workspace isolation, `OBS-02d` stale search guard)

### Phase 4 — RED-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.040s`)
  - `cmd/server`: pass (`2.239s`)
  - `internal/account`: pass (`16.771s`)
  - `internal/analytics`: pass (`5.957s`)
  - `internal/auth`: pass (`7.815s`)
  - `internal/billing`: pass (`4.333s`)
  - `internal/capability`: pass (`4.067s`)
  - `internal/deploy`: pass (`6.619s`)
  - `internal/gateway`: pass (`31.519s`)
  - `internal/gateway/protocol`: pass (`1.025s`)
  - `internal/payment`: pass (`14.580s`)
  - `internal/redisx`: pass (`1.019s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.92s` typecheck, `7.97s` generate, 22 routes)

### Phase 4 — OBS-02
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.040s`)
  - `cmd/server`: pass (`2.286s`)
  - `internal/account`: pass (`16.511s`)
  - `internal/analytics`: pass (`5.824s`)
  - `internal/auth`: pass (`7.869s`)
  - `internal/billing`: pass (`4.506s`)
  - `internal/capability`: pass (`4.053s`)
  - `internal/deploy`: pass (`6.568s`)
  - `internal/gateway`: pass (`30.379s`)
  - `internal/gateway/protocol`: pass (`1.022s`)
  - `internal/payment`: pass (`15.156s`)
- `cd web && npm run typecheck && npm run generate`: passed (`9.16s` typecheck, `7.92s` generate, 22 routes)

### Phase 4 — OBS-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.039s`)
  - `cmd/server`: pass (`2.196s`)
  - `internal/account`: pass (`16.624s`)
  - `internal/analytics`: pass (`2.264s`)
  - `internal/auth`: pass (`7.900s`)
  - `internal/billing`: pass (`4.405s`)
  - `internal/capability`: pass (`4.041s`)
  - `internal/deploy`: pass (`6.497s`)
  - `internal/gateway`: pass (`30.265s`)
  - `internal/gateway/protocol`: pass (`1.021s`)
  - `internal/payment`: pass (`16.286s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.70s` typecheck, `8.01s` generate, 22 routes)

### Phase 3B — OPS-03
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.042s`)
  - `cmd/server`: pass (`2.246s`)
  - `internal/account`: pass (`16.509s`)
  - `internal/auth`: pass (`7.825s`)
  - `internal/billing`: pass (`4.428s`)
  - `internal/capability`: pass (`4.044s`)
  - `internal/deploy`: pass (`6.633s`)
  - `internal/gateway`: pass (`29.855s`)
  - `internal/gateway/protocol`: pass (`1.024s`)
  - `internal/payment`: pass (`14.969s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.65s` typecheck, `7.97s` generate, 22 routes)

### Phase 3B — OPS-02e
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.025s`)
  - `cmd/server`: pass (`2.242s`)
  - `internal/account`: pass (`13.907s`)
  - `internal/auth`: pass (`7.850s`)
  - `internal/billing`: pass (`4.425s`)
  - `internal/capability`: pass (`4.031s`)
  - `internal/deploy`: pass (`6.611s`)
  - `internal/gateway`: pass (`30.101s`)
  - `internal/gateway/protocol`: pass (`1.022s`)
  - `internal/payment`: pass (`15.153s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.66s` typecheck, `7.94s` generate, 22 routes)

### Phase 3B — OPS-02a..d
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.022s`)
  - `cmd/server`: pass (`2.232s`)
  - `internal/account`: pass (`13.991s`)
  - `internal/auth`: pass (`7.874s`)
  - `internal/billing`: pass (`4.248s`)
  - `internal/capability`: pass (`4.021s`)
  - `internal/deploy`: pass (`6.545s`)
  - `internal/gateway`: pass (`28.413s`)
  - `internal/gateway/protocol`: pass (`1.022s`)
  - `internal/payment`: pass (`12.988s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.72s` typecheck, `7.87s` generate, 22 routes)

### Phase 3B — OPS-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.023s`)
  - `cmd/server`: pass (`2.236s`)
  - `internal/account`: pass (`9.762s`)
  - `internal/billing`: pass (`2.505s`)
  - `internal/capability`: pass (`3.989s`)
  - `internal/deploy`: pass (`6.488s`)
  - `internal/gateway`: pass (`27.674s`)
  - `internal/gateway/protocol`: pass (`1.021s`)
  - `internal/payment`: pass (`10.900s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.29s` typecheck, `7.77s` generate, 22 routes)

### Phase 3A — GW-02
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.022s`)
  - `cmd/server`: pass (`2.272s`)
  - `internal/account`: pass (`9.724s`)
  - `internal/billing`: pass (`2.556s`)
  - `internal/deploy`: pass (`6.362s`)
  - `internal/gateway`: pass (`25.016s`)
  - `internal/gateway/protocol`: pass (`1.022s`)
  - `internal/payment`: pass (`11.403s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.49s` typecheck, `7.84s` generate, 22 routes)

### Phase 3A — GW-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.026s`)
  - `cmd/server`: pass (`2.223s`)
  - `internal/account`: pass (`9.871s`)
  - `internal/billing`: pass (`2.532s`)
  - `internal/deploy`: pass (`6.478s`)
  - `internal/gateway`: pass (`18.724s`)
  - `internal/gateway/protocol`: pass (`1.022s`)
  - `internal/payment`: pass (`11.278s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.33s` typecheck, `7.81s` generate, 22 routes)

### Phase 2 — LED-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.024s`)
  - `cmd/server`: pass (`2.187s`)
  - `internal/account`: pass (`9.711s`)
  - `internal/billing`: pass (`2.408s`)
  - `internal/deploy`: pass (`6.396s`)
  - `internal/gateway`: pass (`12.773s`)
  - `internal/gateway/protocol`: pass (`1.021s`)
  - `internal/payment`: pass (`12.232s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.42s` typecheck, `7.82s` generate, 22 routes)

### Phase 2 — DEP-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.026s`)
  - `cmd/server`: pass (`2.234s`)
  - `internal/account`: pass (`9.630s`)
  - `internal/billing`: pass (`1.875s`)
  - `internal/deploy`: pass (`6.456s`)
  - `internal/gateway`: pass (`10.158s`)
  - `internal/gateway/protocol`: pass (`1.021s`)
  - `internal/payment`: pass (`11.646s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.45s` typecheck, `7.81s` generate, 22 routes)

### Phase 2 — TEN-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.023s`)
  - `cmd/server`: pass (`2.213s`)
  - `internal/account`: pass (`9.716s`)
  - `internal/billing`: pass (`1.906s`)
  - `internal/deploy`: pass (`2.857s`)
  - `internal/gateway`: pass (`10.035s`)
  - `internal/gateway/protocol`: pass (`1.023s`)
  - `internal/payment`: pass (`11.347s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.45s` typecheck, `7.85s` generate, 22 routes)

### Phase 1 — PAY-01 & PAY-02
- Passed cleanly in commit `4c46d11`.

## Commits
- `c3db528`: Phase 0 parity matrix and progress tracking baseline (`docs/migration/parity.md`, `docs/migration/progress.md`).
- `4c46d11`: Phase 1 (`PAY-01`, `PAY-02`) payment checkout lifecycle, verified webhooks, and lock-free refunds.
- `06f7b5a`: Phase 2 (`TEN-01`) workspace members, invitations, ownership transfer, and workspace-scoped RBAC.
- `343bab8`: Phase 2 (`DEP-01`) versioned Cloudflare Worker deployments and verified remote rollback.
- `b147864`: Phase 2 (`LED-01`) admission pricing pinning, explicit undercollection accounting, and ledger integrity.
- `3bcc77c`: Phase 3A (`GW-01`) `/v1/messages/count_tokens`, images, audio, durable videos, and multipart limits.
- `ed2b2d0`: Phase 3A (`GW-02`) input token ceiling, context compaction, usage anomaly capping, affinity, and routing profiles.
- `0d3a3ce`: Phase 3B (`OPS-01`) provider cooldown reset, app price overrides, API key lifecycle/rotation/scopes, and cross-instance revocation.
- `13098db`: Phase 3B (`OPS-02a..d`) email verification, password recovery, sessions, user status, default model, package soft-archive, and bulk redemption codes.
- `b8dbb5b`: Phase 3B (`OPS-02e`) quota grants, membership plans, and Stripe/manual recurring subscriptions.
- `ab408a9`: Phase 3B (`OPS-03`) app update/disable, runtime token rotation, sample app E2E attribution, and CLI command parity.
- `e128d55`: Phase 4 (`OBS-01`) durable usage outbox, idempotent hourly rollups, and multi-currency financial reporting.
- `564946d`: Phase 4 (`OBS-02`) indexed request log filtering, scoped export, and opt-in redacted session capture.
- `cf8c821`: Phase 4 (`RED-01`) optional Redis client, shared atomic rate limits, cache epoch invalidation, cooldown sync, and outage fallback.
- Pending UI-01 + CI + Docs commit (`web/app/{layouts,pages}/`, `web/package*.json`, `scripts/test-browser-e2e.mjs`, `.github/workflows/ci.yml`, `README.md`).

## Manual External Sandbox Checklist
Live external provider sandboxes were not touched during automated runs (local verification used HTTP/crypto/RESP2 fixtures against real PostgreSQL and headless Chrome). Before production cutover, verify in staging with real credentials:
1. **Stripe Test Mode (`PAY-01`, `PAY-02`, `OPS-02e`)**: Create a Checkout Session for both one-time credit recharge and recurring membership subscription using Stripe test keys; complete payment via Stripe Checkout & Stripe CLI webhook forwarding (`checkout.session.completed`, `invoice.paid`, `invoice.payment_failed`, `customer.subscription.deleted`), and confirm a full/partial refund via Dashboard / `/api/v1/payment/orders/{id}/refund`.
2. **WeChat Pay v3 Sandbox (`PAY-01`, `PAY-02`)**: Configure `wechat_pay` account with merchant certificate/private key and APIv3 key; create JSAPI/Native order, verify signed callback decryption & AEAD signature verification, and confirm refund callback settles wallet reversal accurately.
3. **Cloudflare Workers & Custom Domains (`DEP-01`)**: Configure a staging Cloudflare Account ID & Workers API Token in **Admin → Deploy**; publish Version A -> Version B -> rollback to Version A and inspect live `/live/{workerName}` + Cloudflare Dashboard active deployment version.
4. **SMTP Email Delivery (`OPS-02a`)**: Set `SMTP_HOST`, `SMTP_PORT`, `SMTP_USER`, `SMTP_PASS`, `SMTP_FROM`; verify email verification code and password reset delivery end to end.
5. **External Redis 7 Server (`RED-01`)**: Optionally run `TEST_REDIS_URL=redis://127.0.0.1:6379/0 go test -race -p 1 -count=1 ./internal/redisx ./internal/gateway` (also enforced in CI `go-test` job).

## Unresolved Issues & Sandbox Notes
- Disposable local PostgreSQL `soloapi_test` is PostgreSQL 18.7; CI runs PostgreSQL 17 and Redis 7.
- Live Stripe / WeChat Pay / Cloudflare / SMTP external sandbox credentials are not configured in this local environment; all 59 parity items passed automated verification using PostgreSQL + local HTTP/crypto/RESP2 fixtures + headless Chrome Playwright E2E.

## Next ID
- None (all 59 eligible parity rows verified locally; external live sandbox checks remain in the manual checklist above)
