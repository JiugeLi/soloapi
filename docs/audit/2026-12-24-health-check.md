# SoloAPI health check — 2026-12-24

Baseline: `main` at `109807d` plus open PR #17 head `f85dcd2` (this pass extends that
branch and its PR). Other open PRs at the start: #12, #13, #14, #15, #16; none touches
`internal/deploy`, and this pass does not touch their files.

## Verdict

The 2026-12-23 audit closed stale in-flight reclamation but left one open lead: a
deployment or rollback killed after Cloudflare activated the new version and before
`verify_active` returned leaves the remote Worker on a version whose bound
`SOLOAPI_RUNTIME_TOKEN` Core has not accepted (`apps.runtime_token_hash` still points at
the previous deployment). Stale recovery then only marked the local row terminal, so the
live App kept failing runtime authentication until an operator retried the deploy or
rollback.

Reproduced on `f85dcd2` with the new tests applied and no implementation change (mock
Cloudflare, disposable PostgreSQL 18.7, dedicated database `soloapi_reconcile_1224`):

- deploy crash after activation: stale `running` row for `ver_2` while the remote serves
  `ver_2` and Core still accepts token A; the sweep marked the row `failed` with the
  generic retry message and left the remote active version on the unaccepted `ver_2`.
- rollback crash after activation: stale `rolling_back` target row for `ver_1` while the
  remote serves `ver_1` and Core still accepts token B; the sweep returned the row to
  `rolled_back` and left the remote on the unaccepted `ver_1`.
- next-deploy path: the pre-insert recovery of a later deploy likewise only cleared the
  stale row without restoring the previous active version.

Root cause: stale recovery was a single local `UPDATE`; no code compared the remote
active version against the version recorded on the interrupted row, even though
activation precedes verification and the token switch by design.

## Fixed in this commit

**`internal/deploy/deploy.go`**

- Split the local status sweep into `reclaimStaleInflightRows` (unchanged SQL) and a
  `Service.recoverStaleInflight` path that first collects stale in-flight rows carrying a
  recorded `worker_version_id` and `integration_id`.
- `reconcileStaleRemote` decrypts the integration token (existing
  `loadIntegrationToken`), reads the remote active version with the existing Cloudflare
  client under a 5-second `staleReconcileTimeout`, and compares it with the interrupted
  row's version. When Cloudflare serves that version, it re-activates the deployment
  currently recorded `active` for the App (which is the previously live version for both
  a running deploy and a claimed rollback) using the existing detached
  `restoreActiveVersion` helper. The row's `error_message` then records the restored
  version and keeps the retry instruction.
- If no previous active version exists, or the restore fails, the row is still finalized
  with a message stating that the remote version is unverified and why. If the remote
  serves another version, the integration cannot be loaded, or the remote read fails, the
  row keeps the existing generic retry message and no remote call is made.
- `DeployApp` calls the Service recovery before the in-flight INSERT; `RollbackDeployment`
  resolves the App and runs the Service recovery before opening the claim transaction, so
  remote checks never hold row locks. `Service.RecoverStaleInflight` (startup sweep) uses
  the same path. Fresh rows (younger than 6 minutes) are still never touched.

**`internal/deploy/deploy_test.go`**

- `TestRecoverStaleDeployAfterActivationRestoresPreviousActiveVersion`: startup sweep on
  a crash-after-activation state restores the previous version, the previous token is
  accepted again, the unpublished token stays rejected, and the row records the restore
  with a retry instruction.
- `TestRecoverStaleRollbackAfterActivationRestoresActiveVersion`: the rollback variant;
  the target row returns to `rolled_back`, the active version and token are restored on
  the remote Worker.
- `TestNextDeployReconcilesInterruptedActivationAndSkipsUnswitchedRemote`: negative case
  where the interrupted row's version never reached the remote (only the generic failed
  row is written, remote version and accepted token unchanged); then a later deploy's
  pre-insert recovery restores the previous active version before uploading and
  activating its own version.

**Docs.** `README.md` and `README.zh-CN.md` deployment runtime-token item describe the
remote check during stale reclamation.

## Compatibility and rollback

- HTTP status codes, payload shapes and schema are unchanged; migration `0017` remains
  the latest. Recovery adds bounded outbound reads to Cloudflare only for stale in-flight
  rows that recorded a version and integration; ordinary deploy, rollback and fresh-row
  conflicts are unaffected.
- Reverting this commit restores local-only reclamation: stale rows still clear and
  unblock later operations, but the remote Worker is left on the unaccepted version until
  the operator retries.

## Verification for this commit

Executed on Ubuntu 26.04 (`pve-vm102` / `ubuntu-2604`), Go 1.24.4, PostgreSQL 18.7,
disposable databases only:

- Baseline `f85dcd2` + tests only: all three new tests fail (rows carry only the generic
  "interrupted before completion" message; remote active version is not restored).
- After fix: `internal/deploy` full package passes, including the new tests; `gofmt -l .`
  empty; `go vet ./...` clean; `staticcheck` (2025.1.1) clean;
  `go test -race -p 1 -count=1 ./...` on fresh disposable database `soloapi_full_1224`;
  `scripts/acceptance-smoke.sh` on separate fresh disposable database
  `soloapi_smoke_1224`.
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
5. **Stale reclamation when the integration token is unavailable**: the remote check is
   skipped and the row is finalized with the generic message, so a remote Worker left on
   an unaccepted version still requires a retry deploy or rollback.
