# SoloAPI health check — 2026-12-23

Baseline: `main` at `109807d` plus open PR #17 head `d412d9f` (this pass extends that
branch and its PR). Other open PRs at the start: #12, #13, #14, #15, #16; none touches
`internal/deploy` or `cmd/server`, and this pass does not touch their files.

## Verdict

The 2026-12-21 audit left one open lead: a deployment or rollback row left in
`running` / `rolling_back` by a server process crash (or by a terminal status write
that failed after its bounded retry window) permanently occupies the
`app_deployments_one_inflight_per_app_idx` unique index. Every later deploy and every
rollback for that App then returned `409 deployment_in_progress` with no supported
recovery path short of manual SQL.

Reproduced on `d412d9f` with the new tests applied and no implementation change (mock
Cloudflare, disposable PostgreSQL 18.7, dedicated database `soloapi_stale_1223`):

- deploy: App live on `v1`; a `running` row left with `updated_at` 10 minutes old makes
  the next deploy return `409` (`deploy after a crashed deployment: code=409`).
- rollback: App live on `v2`, target `v1`; a `rolling_back` row left with `updated_at`
  10 minutes old makes the rollback return `409` (`rollback after a crashed rollback:
  code=409`).

Root cause: no code path ever inspected or reclaimed in-flight rows. `DeployApp`
inserts `running` and `RollbackDeployment` claims `rolling_back`, both bounded by the
5-minute `operationTimeout` once committed, but a killed process cannot write its
terminal status and the unique partial index treats the orphan as a live operation.

## Fixed in this commit

**`internal/deploy/deploy.go`**

- `inflightStaleAfter = operationTimeout + time.Minute` (6 minutes): an in-flight row
  whose last update is older than the bounded operation window plus margin cannot
  belong to a live operation, because commits and progress updates always refresh
  `updated_at` and operations are bounded at 5 minutes.
- `recoverStaleInflight(ctx, execer, appID)` updates stale rows in place: `running` →
  `failed` with "retry the deployment", `rolling_back` → `rolled_back` with "retry the
  rollback". Rows newer than the threshold are untouched, so a live concurrent
  operation still yields `409`. A nil `appID` sweeps all Apps.
- `DeployApp` runs the per-App recovery on its detached write context before the
  in-flight INSERT; `RollbackDeployment` runs it inside the claim transaction after
  resolving the App, before reading the target row's status, so an orphaned
  `rolling_back` target no longer fails its own status check.
- `Service.RecoverStaleInflight(ctx)` runs the all-App sweep on startup.

**`cmd/server/main.go`**

- Startup calls `deploySvc.RecoverStaleInflight(ctx)` after migrations/service
  construction and logs the recovered count (or warns on failure without stopping the
  server).

**`internal/deploy/deploy_test.go`**

- `TestStaleInflightDeployRowRecoversOnNextDeploy`: stale `running` row → next deploy
  returns `201`, row becomes `failed` with retry text, remote version and token match
  the new deployment, previous token rejected; negative case: a fresh `running` row
  (age 0) still returns `409` and stays `running`.
- `TestStaleRollingBackRowRecoversOnNextRollback`: stale `rolling_back` target → rollback
  returns `200`, target `active`, previous deployment `rolled_back`, remote version and
  token match; negative case: a fresh `rolling_back` row still returns `409` and stays
  `rolling_back`.
- `TestRecoverStaleInflightSweepsOrphanedRows`: startup sweep maps stale `running` →
  `failed` and stale `rolling_back` → `rolled_back`, is idempotent on repeat, and leaves
  a fresh `running` row untouched.

**Docs.** `README.md` and `README.zh-CN.md` deployment runtime-token item describe the
stale in-flight reclamation rule.

## Compatibility and rollback

- HTTP status codes and payload shapes are unchanged. No schema change; migration
  `0017` remains the latest.
- Behavior change: a row older than 6 minutes in `running` / `rolling_back` is now
  finalized by the startup sweep or the next deploy/rollback. A live operation longer
  than 6 minutes without any `updated_at` refresh cannot occur because the operation
  context and every upstream HTTP call are bounded well below that.
- Reverting this commit restores the previous behavior where orphaned in-flight rows
  require manual SQL to clear; the token-continuity, verify-recovery and
  client-disconnect fixes are unaffected.

## Verification for this commit

Executed on Ubuntu 26.04 (`pve-vm102`), Go 1.24.4, PostgreSQL 18.7, disposable
databases only:

- Baseline `d412d9f` + tests only: both new endpoint tests fail with `409`.
- After fix: three new tests pass; full `./internal/deploy` package passes.
- Fresh clone of the pushed commit: `gofmt -l .` empty; `go vet ./...` clean;
  `staticcheck` (2025.1.1) clean; `go test -race -p 1 -count=1 ./...` on a fresh
  disposable database; `scripts/acceptance-smoke.sh` on a separate fresh disposable
  database; CI four jobs green.
- Not run: `web/` build and browser E2E (no frontend changes); live Cloudflare.

## Next highest-value gaps

1. **B-07 (P2)** Move SPA bearer tokens out of `localStorage` into `HttpOnly` cookies
   with CSRF handling; blocked on PR #12, which edits the same `useSoloApi.ts` and
   `internal/auth` files.
2. **B-06 (P2)** Land PR #12 (login throttling) and re-verify `429` and reset-on-success
   against staging.
3. **Second-App update isolation** assertion in `examples/reference-journeys` (PR #14
   currently owns `journey_test.go`).
4. **Compose live boot** (`docker compose up -d --build`) on a host with normal image
   pull bandwidth; PR #13 covers config-level verification.
5. **Remote reconciliation after a crash mid-activation**: a deploy killed between
   activation and `verify_active` leaves the remote Worker on the uploaded version while
   Core keeps the previous token; a retry deploy repairs it, but there is no proactive
   check comparing the remote active version against the recorded one.
