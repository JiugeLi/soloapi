# SoloAPI Health Check & `AGENTS.md` Gap Analysis (2026-12-14)

- **Baseline**: `main` at `17bd8cf` (after `259ab50` and `17bd8cf` updates to `AGENTS.md` and `README.md`)
- **Related open PR**: `#1` (`audit/tenant-isolation-and-billing-safety`, branched from `2bb771e`)
- **Verification environment**: Ubuntu 24.04, Go `1.24.3`, PostgreSQL `16.16`, Redis `7.0.15`, Node `v22.23.5`, Google Chrome headless

## 1. Live Verification Baseline on `main` (`17bd8cf`)

Unlike earlier offline reviews, the full verification suite was executed locally against live PostgreSQL 16 and Redis 7:

- `go vet ./...` — **PASS**
- `CGO_ENABLED=1 TEST_DATABASE_URL=... TEST_REDIS_URL=... go test -race -p 1 -count=1 ./...` — **PASS** (all packages: `cmd/cli`, `cmd/server`, `internal/account`, `internal/analytics`, `internal/auth`, `internal/billing`, `internal/capability`, `internal/deploy`, `internal/gateway`, `internal/gateway/protocol`, `internal/payment`, `internal/redisx`)
- `cd web && npm run typecheck && npm run generate` — **PASS**
- `PLAYWRIGHT_CHROME_PATH=/usr/bin/google-chrome TEST_DATABASE_URL=... npm run test:e2e` — **PASS** (setup wizard, admin & portal screens at 1440x900 and 390x844, two-tab `TEN-01e` isolation, `OBS-02d` stale search guard)
- `gofmt -l .` — **20 files with formatting drift** (listed in Section 4)

## 2. Gap Analysis vs `AGENTS.md` Goals

| `AGENTS.md` Goal | Current State on `main` (`17bd8cf`) | Gap / Risk | Status / Owner |
| --- | --- | --- | --- |
| **Tenant & Workspace Isolation** | `users` scoped by `(workspace_id, app_id, email)`; cross-workspace RBAC tests pass. | Public auth handlers accept `app_id` without checking `AppBelongsToWorkspace`; `X-SoloAPI-Workspace-Slug` active in `ENV=prod`. | Addressed in **PR #1** (`internal/auth/`). |
| **First Delivery & Visible Charge** | `request_logs` records `charge_nano_usd`; buffered responses lack a charge header on `main`. | Chat/text header `X-SoloAPI-Charge-Nano-USD` added in PR #1, but `internal/gateway/media.go` and `internal/gateway/videos.go` still omit it; `undercollected_nano_usd` is not surfaced to callers. | Partially in PR #1; media/video gap open. |
| **Long-Running Task Budgets** | Task holds expire on fixed TTL; only request holds are renewed on activity. | Multi-call agent workflows exceeding TTL lose remaining budget mid-run. | Addressed in **PR #1** (`internal/gateway/gateway.go`). |
| **Operability: Missing Costs vs Zero** | `internal/gateway/{gateway,media,videos}.go` compute `CostNanoUSD = 0` when procurement pricing is unconfigured; `internal/analytics/analytics.go` sets `ProfitNanoUSD = ChargeNanoUSD - CostNanoUSD`. | Unconfigured upstream cost is persisted and aggregated as `$0` cost (100% profit), violating `AGENTS.md`: *"Never count a top-up twice or present missing costs as zero."* | **Open** (high-priority operability gap). |
| **Reference Journeys (SoloPPT + 2nd App)** | `README.md` describes SoloPPT + text service as targets; no runnable example existed. | No deterministic offline test proved 2+ metered calls under `X-SoloAPI-Task-Id` + App-side artifact validation + second-App isolation. | **Closed in this PR** (`examples/reference-journeys/`). |
| **Automated Setup & Health Checks** | `ci.yml` runs on push/PR; no `.agents/environment.json`, no scheduled health check, no `gofmt` gate. | Fresh cloud agent sessions require manual Postgres/Redis setup; `gofmt` drift accumulates silently. | **Closed in this PR** (`.agents/environment.json`, `scripts/setup-env.sh`, `.github/workflows/health-check.yml`). |

## 3. Code Optimization Recommendations (Prioritized)

1. **P0 — Distinguish missing upstream cost from `$0` cost (`internal/gateway`, `internal/analytics`, `migrations`)**
   - Add `cost_known BOOLEAN NOT NULL DEFAULT false` (or nullable `cost_nano_usd` / `profit_nano_usd`) on `request_logs` and `usage_hourly_rollups`.
   - Only mark `cost_known = true` when the route or capability has explicit procurement pricing (`ProcurementInputNanoUSD > 0 || ProcurementOutputNanoUSD > 0 || ProcurementNanoUSD > 0`, or an explicit `is_free_procurement` flag).
   - In analytics overview and UI (`web/app/pages/admin/`), display profit as *"Unknown (missing upstream cost)"* when `cost_known = false` rather than 100% margin.

2. **P0 — Document or enforce the payment webhook trust boundary (`internal/payment/webhooks.go`)**
   - Currently, a Workspace admin with `billing:manage` supplies their own `webhook_secret`, which lets them self-sign `checkout.session.completed` for pending orders.
   - If SoloAPI Core is operated with centrally funded upstream providers, require either operator-level webhook verification or explicit provider-billing reconciliation before crediting wallets.

3. **P1 — Emit `X-SoloAPI-Charge-Nano-USD` on media and video responses (`internal/gateway/media.go`, `internal/gateway/videos.go`)**
   - Align image, audio, and video endpoints with chat/text endpoints so every metered gateway response reports its settled debit consistently.

4. **P1 — Add rate limiting on public auth endpoints (`internal/auth/handler.go`)**
   - `/api/v1/auth/login` and `/api/v1/auth/password/request` currently have no per-IP or per-account throttling. Reuse the existing `RateLimiter` (`internal/gateway/ratelimit.go`, with optional Redis backing) to protect against credential stuffing.

5. **P2 — Resolve `gofmt` drift and enable `gofmt -l .` as a hard CI gate**
   - After PR #1 merges, run `gofmt -w .` across the 20 currently unformatted files (`internal/account/{handler,members,runtime,tenancy_test}.go`, `internal/analytics/{analytics_test,logs_capture_test,logs_query,rollups}.go`, `internal/billing/billing.go`, `internal/deploy/deploy_test.go`, `internal/gateway/{gateway,gateway_test,media_test,redis_test,selector,videos}.go`, `internal/payment/{payment_test,providers,subscriptions_test,webhooks}.go`) and enforce `test -z "$(gofmt -l .)"` in `.github/workflows/ci.yml`.

6. **P2 — Harden console session storage (`web/`)**
   - Move admin/portal session bearer tokens from `localStorage` to `HttpOnly; SameSite=Lax` cookies to reduce XSS token exfiltration risk.

## 4. Documentation Recommendations

1. **Add `CONTRIBUTING.md`**: Point contributors and coding agents to `AGENTS.md`, `scripts/setup-env.sh`, the disposable `soloapi_test` requirement, and the PR checklist (`gofmt`, `go vet`, `go test -race -p 1 ./...`, `web` typecheck/generate/e2e).
2. **Add `SECURITY.md`**: Document vulnerability reporting, `MASTER_ENCRYPTION_KEY` rotation/backup expectations, `ENV=prod` host-resolution requirements, and the payment webhook trust boundary.
3. **Document `examples/reference-journeys/` in `README.md`**: Link the runnable offline SoloPPT + second-App acceptance test under the Verification section so new developers have an immediate, zero-cost reference implementation.
4. **Document `undercollected_nano_usd` and `CostNanoUSD` semantics**: Clarify in `README.md` / API docs when a debit is capped by wallet/daily-limit (`undercollected_nano_usd > 0`) and when upstream cost is unconfigured.
