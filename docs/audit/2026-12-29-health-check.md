# SoloAPI health check — 2026-12-29

- **Baseline**: `origin/main` at `064b61e` (PR #20 integration). Open PRs #21 and #22 left untouched.
- **Branch**: `audit/app-catalog-read-isolation`, commits `28319f2` (repro test) → `bdad8d8` (fix).
- **Environment**: Ubuntu host `100.80.0.7`, Go 1.24.4, PostgreSQL 18.7, disposable databases only.

## Gap

The second-App acceptance row requires that reads and writes cannot cross App boundaries. Credit packages and membership plans are stored per App (`credit_packages.app_id`, `membership_plans.app_id`), and ordering or subscribing with another App's package is already rejected by `loadActivePackage` (scoped to `workspace_id` + `app_id`). Listing was not scoped the same way:

- `GET /api/v1/payment/packages?app_id=<app2>` and `GET /api/v1/payment/plans?app_id=<app2>` took the query `app_id` verbatim for any authenticated caller in the same Workspace. Only `include_archived` and a foreign `workspace_id` required `billing:manage`; an ordinary buyer of App 1 (no `billing:manage`) could enumerate App 2's active catalog.
- Orders (`handleListOrders`), request logs, hourly rollups and quota grants already gate the `app_id` filter behind `billing:manage` / `analytics:read` / `users:manage`, so the catalog endpoints were inconsistent with the rest of the console contract.
- An explicit `app_id` that did not belong to the resolved Workspace returned an empty list instead of an actionable `403`.

## Reproduction (baseline `28319f2`, test only)

`internal/payment/app_catalog_isolation_test.go` creates a second App in the same Workspace, gives it one package and one plan, and calls the catalog endpoints as the App 1 buyer:

```
App 1 buyer listing App 2 packages: got 200 {"packages":[{"...","app_id":"<app2>","name":"App 2 Secret Pack",...}]}, want 403
```

## Change

- `internal/payment/handler.go`: new `resolveCatalogAppFilter` helper used by `handleListPackages` and `handleListPlans`. A caller without `billing:manage` is pinned to their own App; passing a different `app_id` returns `403 forbidden` (`missing required workspace permission: billing:manage`). Billing operators keep the cross-App filter, and an explicit `app_id` is checked against `apps(workspace_id)` — a foreign App returns `403 forbidden` (`app belongs to another workspace`), matching the create-package/plan handlers. Behaviour without `app_id`, with `include_archived=true`, and with a foreign `workspace_id` is unchanged.
- `internal/payment/app_catalog_isolation_test.go`: asserts the `403` for both endpoints from the App 1 buyer, that the buyer still reads its own catalog with and without its own `app_id`, that App 2's buyer sees only App 2's package and cannot request App 1's, that the owner keeps the cross-App filter for packages and plans, and that a foreign-Workspace `app_id` is `403` for the owner.
- `README.md` / `README.zh-CN.md`: document the per-App catalog read rule.

No schema migration, no pricing or ledger change, no change to the SPA (it calls the endpoints without `app_id`).

## Verification

- Baseline `28319f2` on a fresh clone with the new test: fails as shown above.
- Pushed head `bdad8d8` on a fresh clone (`~/soloapi_catalog_repro`, DB `soloapi_catalog_1229`):
  - Targeted test passes (`ok github.com/JiugeLi/soloapi/internal/payment`).
  - `gofmt -l .` empty; `go vet ./internal/payment/...` clean; `staticcheck ./internal/payment/...` (2025.1.1) clean.
  - `go test -count=1 -p 1 ./internal/payment/...` passes (8.8 s).
  - Full `go test -race -p 1 -count=1 ./...` and `scripts/acceptance-smoke.sh` recorded in the PR checks (fresh disposable databases, ports 18185/18196).
- Not run: live payment providers, `web/` build and browser E2E (no frontend change).

## Rollback

Revert `bdad8d8` (code) and `28319f2` (test). Pure handler logic, no data migration.

## Next highest-value gaps

1. Per-session CSRF token (double-submit) if deployments ever allow same-site subdomains to share the console origin.
2. Live Compose boot check (`docker compose up`) still config-verified only.
3. Open PRs #21 (gateway `Idempotency-Key` replay guard) and #22 (HttpOnly console session cookie) await human review.
