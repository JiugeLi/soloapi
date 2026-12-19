# SoloAPI health check — 2026-12-19

Baseline `main` at `109807d`. Open PRs at the start of this pass: #12 (login guards and
console auth), #13 (video charge header and Compose operability), #14 (reference-journey
order-funded delivery), #15 (disabled-App portal access enforcement) and #16 (refund
retry amounts, opened 01:05 UTC). None of them touches `internal/deploy`, and this pass
does not touch their files.

## Verdict

`AGENTS.md` requires that an upgrade or removal keep existing clients working
("Upgrade and removal: Existing clients still work") and that an operator can "recover
safely" after a failed step. The Cloudflare Workers publishing path violated both for the
App Runtime credential (`SOLOAPI_RUNTIME_TOKEN` -> `apps.runtime_token_hash`).

`DeployApp` generated a new runtime token and immediately overwrote
`apps.runtime_token_hash` *before* creating the deployment row, uploading the Worker
version or verifying it. A newly uploaded Worker version carries the new token in its
bindings, while every previously live version keeps the token it was uploaded with. As a
result, on `main@109807d`:

1. **An in-flight deploy** revoked the live App's token as soon as the request started.
2. **A failed deploy** (upload or activation rejected, or a concurrent deploy rejected
   with `409 deployment_in_progress`) left the previously active Worker running with a
   token Core no longer accepted, and the replacement token was never returned to the
   caller. The live App answered `401` on every `/api/v1/app-runtime/*` call until
   another deploy succeeded.
3. **A verified rollback** re-activated an older Worker version whose binding carries the
   token from its original upload, while `apps.runtime_token_hash` still held the newest
   deployment's token. The rolled-back App was rejected with `401`.

Measured on the baseline (test file from this branch applied to `main@109807d`,
disposable PostgreSQL 18.7):

- `in-flight deploy revoked the live token B: got 401`
- `failed upload revoked the live token B: got 401`
- after a successful rollback to A: `token A returned 401 (expected 200)`

## Fixed in this PR

**Schema (additive, `migrations/0017_deployment_runtime_tokens.sql`).**
- `app_deployments.runtime_token_hash TEXT NOT NULL DEFAULT ''` stores the hash of the
  token bound into that deployment's Worker version. Rows created before the migration
  keep the empty default.

**Deploy (`internal/deploy/deploy.go`).**
- `DeployApp` no longer writes `apps.runtime_token_hash` up front. The new token hash is
  stored on the `running` deployment row at insert, so a `409` conflict on the
  one-inflight-per-App index leaves the App untouched.
- `apps.runtime_token_hash` switches to the new hash only after `verify_active` confirms
  the uploaded version is the remote active version. Failures before that point (token
  check, upload, activation, verification mismatch) leave the live token in place; a
  failure in the later optional `bind_domain` step keeps the live worker authenticated.
- `RollbackDeployment` restores the target deployment's stored hash in the same database
  transaction that marks it active again, so the re-activated version's binding and Core
  agree. Deployments recorded before migration `0017` have no stored hash and leave the
  current token unchanged; the next deploy rotates it.

**Docs.** `README.md` and `README.zh-CN.md` describe the token lifecycle and update the
migration range.

## Compatibility and rollback

- HTTP contracts, status codes and payloads are unchanged. The hash column is internal
  and never serialized (`runtimeTokenHash` is unexported).
- Deployment behaviour for existing records is unchanged until the next deploy, which
  records a hash and enables token restoration on rollback.
- API keys remain unaffected; a manual `rotate-runtime-token` call still takes effect
  immediately, as before.
- Rollback of this change: revert the code commit. The additive column can stay; drop it
  only together with the code.

## Verification for this PR

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, on a checkout of the pushed head
(`09175af`), disposable databases only:

- Baseline reproduction: new test fails on `main@109807d` at the first assertion
  (`in-flight deploy revoked the live token B: got 401`); a minimal rollback-only repro
  fails with `token A returned 401 (expected 200)`; the failed-upload case fails with
  `failed upload revoked the live token B: got 401`.
- Branch head: `gofmt -l .` empty; `go vet ./...` clean; `staticcheck ./...` (2025.1.1)
  clean.
- Targeted: `go test -race -p 1 -count=1 -run 'TestDeploymentRuntimeTokenSurvivesFailureAndRestoresOnRollback|TestCloudflareAppDeployAndRuntimeFlow|TestCloudflareRollbackCycleFailureAndConcurrency' ./internal/deploy/`
  — all pass. The new test covers A -> B (A rejected), in-flight C with a `409`
  concurrent attempt (B still accepted), C live (B rejected), failed upload and failed
  activation (C still accepted), rollback to A (A accepted, C rejected), roll-forward to C
  (C accepted, A rejected).
- Full suite: `TEST_DATABASE_URL=…/soloapi_audit_test go test -race -p 1 -count=1 ./...`
  — 13 packages with tests pass, exit 0.
- `SMOKE_DATABASE_URL=…/soloapi_smoke ./scripts/acceptance-smoke.sh` — 19 checks,
  `RESULT: all acceptance checks passed`.
- Not run: `web/` build and browser E2E (no frontend changes); live Cloudflare (mock
  Cloudflare client, as in the existing deploy tests).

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
5. **Deploy verification-failure ambiguity** (`internal/deploy`): if Cloudflare accepts
   `activate_version` but the following `verify_active` call fails (network error or
   version mismatch), Core keeps the prior token because the remote state is unknown.
   A retry of the deploy is the recovery path; an explicit active-version read or
   operator runbook step could make that state self-healing.
