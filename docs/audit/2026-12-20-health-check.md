# SoloAPI health check — 2026-12-20

Baseline: `main` at `109807d` plus open PR #17 head `a8b1339` (this pass extends that
branch and its PR). Other open PRs at the start: #12, #13, #14, #15, #16; none touches
`internal/deploy`, and this pass does not touch their files.

## Verdict

`AGENTS.md` requires that an operator can recover safely from a failed step and that
upgrades or removals keep existing clients working. PR #17 made `apps.runtime_token_hash`
switch only after `verify_active` confirms the uploaded Worker version is live. One
ambiguity remained, recorded under "Next" in the 2026-12-19 audit:

Cloudflare activation (`activate_version`) happens before verification. If activation
succeeds but the following `verify_active` read fails (Cloudflare 5xx, timeout or network
error), the deployment or rollback was marked failed while Core kept the previous runtime
token. The remote Worker had already been switched to the new version, whose binding
carries the new token, so every `/api/v1/app-runtime/*` request from the live App was
rejected with `401` until a later deployment succeeded. A single transient read error
also failed an otherwise successful deployment even though the new version was active.

Reproduced on `a8b1339` with the new tests applied and no implementation change
(mock Cloudflare, disposable PostgreSQL 18.7):

- deploy: `verify failure left remote active version ver_2, expected restored previous version ver_1`
- rollback: `failed rollback left remote active version ver_1, expected restored ver_2`

## Fixed in this commit

**`internal/deploy/deploy.go`**

- `getActiveVersionForVerify` retries the active-version read up to 3 attempts with
  250 ms backoff. A single transient read error no longer fails a completed activation;
  the test injects one `503` on the read and expects `201` with the new token accepted.
- `DeployApp` and `RollbackDeployment` record the version that was active before they
  call `ActivateWorkerVersion`.
- If the read still fails after activation, Core re-activates that previously active
  version (detached 10 s context so a disconnected client cannot prevent compensation),
  appends `restore_previous_active` or `rollback_restore_previous` to `steps_log`, and
  fails the request with a message telling the operator to retry. If the compensating
  activation also fails, the error states the remote state is unverified and to retry.
  A verification mismatch (the read returned a concrete different version) keeps the
  previous behavior and does not overwrite remote state.

**`internal/deploy/deploy_test.go`**

- Mock Cloudflare gains a one-shot verify failure (`verifyFailOnce`).
- `TestDeployVerifyFailureRestoresPreviousActiveVersion`: A live; B activates but every
  verify read fails -> `502`, remote restored to A, token A still `200`, token B `401`,
  `restore_previous_active` ok, error mentions retry; retry deploy C -> `201`, token C
  accepted, A rejected; one transient read failure on deploy D -> `201`, token D
  accepted, C rejected.
- `TestRollbackVerifyFailureRestoresActiveVersion`: A live, B live; rollback to A with
  failing verify reads -> `502`, remote restored to B, token B still `200`, token A
  `401`, `rollback_restore_previous` ok; retry rollback -> `200` and token A accepted.

**Docs.** `README.md` and `README.zh-CN.md` deployment runtime-token item describe the
retry and restore behavior.

## Compatibility and rollback

- HTTP status codes and payload shapes are unchanged (`502` with the `deployment` object
  on failure, `201`/`200` on success). `steps_log` gains two new step names only.
- No schema change; migration `0017` from PR #17 is still the latest.
- Reverting this commit removes the retry/restore behavior; the earlier token continuity
  changes are unaffected.

## Verification for this commit

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, against the working tree of pushed
branch `audit/deployment-runtime-token-continuity`, disposable databases only:

- Baseline `a8b1339` + tests only: both new tests fail with the messages quoted above.
- After fix: both new tests pass (`-count=1 -v`, 1.08 s and 0.84 s);
  `go test -race -count=1 ./internal/deploy/` passes the whole package (10.8 s).
- `gofmt -l .` empty; `go vet ./...` clean; `staticcheck ./...` (2025.1.1) clean.
- Full suite: `TEST_DATABASE_URL=…/soloapi_audit_test go test -race -p 1 -count=1 ./...`
  — 13 packages with tests pass, exit 0.
- `SMOKE_DATABASE_URL=…/soloapi_smoke ./scripts/acceptance-smoke.sh` —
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
5. **Client disconnect during deploy** (lead from code review, not reproduced this
   pass): `failDeployment`, the success transaction and `failRollback` run their
   bookkeeping updates with the request context. If the client disconnects after the
   `running` row is inserted, those updates can fail and leave the row `running`, which
   the one-inflight-per-App unique index would report as `409` for later attempts.
