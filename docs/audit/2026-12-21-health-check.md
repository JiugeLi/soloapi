# SoloAPI health check — 2026-12-21

Baseline: `main` at `109807d` plus open PR #17 head `93257fe` (this pass extends that
branch and its PR). Other open PRs at the start: #12, #13, #14, #15, #16; none touches
`internal/deploy`, and this pass does not touch their files.

## Verdict

The 2026-12-20 audit left one unreproduced lead: a deploy whose client disconnects while
the deployment is in flight could leave the `app_deployments` row in `running`, keeping
the `app_deployments_one_inflight_per_app_idx` unique index occupied so every later
deploy returned `409 deployment_in_progress`. The same risk applied to a rollback stuck
in `rolling_back`.

Reproduced on `93257fe` with the new tests applied and no implementation change (mock
Cloudflare, disposable PostgreSQL 18.7):

- deploy: the request context is cancelled while `activate_version` is in flight; the
  row stays `Status:running`, the remote Worker is activated on `ver_2` while the App
  keeps the previous runtime token, and the next deploy would conflict.
- rollback: the row stays `Status:rolling_back`.

Root cause: after the `running`/`rolling_back` row is committed, every Cloudflare call,
database update, compensating restore and terminal status write used the HTTP request
context. Cancelling the request made the pipeline return early, and `failDeployment` /
`failRollback` also failed to persist `failed`, leaving the in-flight slot held
indefinitely.

## Fixed in this commit

**`internal/deploy/deploy.go`**

- `DeployApp`: the initial `running` INSERT uses a bounded context detached from request
  cancellation; after the row exists, the whole pipeline (verify, upload, activate,
  verify with retry, token switch, domain binding, final status transaction) runs on
  `context.WithoutCancel(ctx)` with a 5-minute operation timeout.
- `RollbackDeployment`: the `rolling_back` claim transaction and the following pipeline
  use the same detached bounded context.
- `failDeployment` / `failRollback` and the final status transaction write with a fresh
  15-second detached context, so a failure or timeout still records `failed` /
  `rolled_back` and releases the per-App in-flight slot.
- A client disconnect now lets the already-started remote operation finish and record
  `active` with the verified runtime token, instead of abandoning it half-applied.

**`internal/deploy/deploy_test.go`**

- `TestClientDisconnectDuringDeployFinishesAndReleasesInflightSlot`: A is live; deploy B
  is cancelled while `activate_version` is held open, then the mock completes
  activation. Expects `201` with a token, row `active`, remote version matches B,
  token B accepted, and a follow-up deploy C returns `201` and becomes live (no `409`).
- `TestClientDisconnectDuringRollbackFinishes`: A live, B live; rollback to A cancelled
  during activation. Expects A `active`, B `rolled_back`, remote A live, token A `200`,
  token B `401`.

**Docs.** `README.md` and `README.zh-CN.md` deployment runtime-token item describe the
detached bounded execution when a client disconnects.

## Compatibility and rollback

- HTTP status codes and payload shapes are unchanged. No schema change; migration `0017`
  remains the latest.
- Behavior change: a deployment or rollback that has already created its in-flight row
  now completes even if the client disconnects; the client can read the final state via
  `GET /api/v1/apps/{appId}/deployments`. A caller that relied on cancelling the request
  to abort a running remote deployment no longer can (cancellation before the row insert
  still stops the request).
- Reverting this commit restores request-context cancellation; the earlier token
  continuity and verify-recovery changes are unaffected.
- Limitation: a server process crash (not a client disconnect) can still leave a
  `running` row; stale-row recovery is not addressed here.

## Verification for this commit

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, disposable databases only:

- Baseline `93257fe` + tests only: both new tests fail (row `running` / `rolling_back`).
- After fix: both new tests pass; full `./internal/deploy` package passes (8 tests).
- `gofmt -l .` empty; `go vet` clean; `staticcheck` (2025.1.1) clean.
- Full suite: `go test -race -p 1 -count=1 ./...` on a fresh disposable database.
- `scripts/acceptance-smoke.sh` on a separate fresh disposable database with
  `SMOKE_EXPECTED_DATABASE`.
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
5. **Stale `running` deployment row after a server crash** (not a client disconnect):
   needs an ownership/lease or stale cutoff rule before a later deploy can reclaim it.
