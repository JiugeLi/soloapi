# Task idempotency key scoped to the calling Workspace, App and user (2027-01-01)

- **Baseline**: `origin/main@064b61e` + PR #21 head `fe5d8d3` (`audit/gateway-request-idempotency-key-reuse`).
- **Environment**: clean clone of `fe5d8d3` on `jiuge@100.80.0.7` (Go 1.24.4, PostgreSQL 18.7), disposable databases only.

## Finding

`POST /v1/tasks` stores its `idempotency_key` as the `wallet_holds.idempotency_key`
value. Gateway request holds prefix the caller key with Workspace, App and user
(`reserve:<workspace>:<app>:<user>:<key>`), but task creation passed the raw caller
key to `billing.Reserve`. `wallet_holds.idempotency_key` is globally `UNIQUE`, and
`Reserve` treats a matching key that belongs to another wallet, hold type or amount
as `ErrHoldKeyConflict`.

A second App on the same installation (or another user) that sends the same common
key, for example `nightly-job`, therefore receives HTTP 409
`idempotency_key_conflict` instead of its own task budget. The retry key is not
isolated per tenant: one caller's key blocks another App's first task and reveals
that the key is already in use elsewhere.

## Reproduction on the baseline

Test `TestTaskIdempotencyKeyIsScopedToCallerAcrossApps`
(`internal/gateway/task_idempotency_scope_test.go`) creates a second App in the same
Workspace, registers the same email in it, funds its wallet, then creates a task with
`idempotency_key: "nightly-job"` in each App. It also checks that a retry within one
caller returns the same task and that each App can settle only its own task.

On `fe5d8d3` with the test only:

```
=== RUN   TestTaskIdempotencyKeyIsScopedToCallerAcrossApps
    task_idempotency_scope_test.go:111: app2 task with the same idempotency_key: got 409, want 201
--- FAIL: TestTaskIdempotencyKeyIsScopedToCallerAcrossApps (2.36s)
```

## Change

- `internal/gateway/gateway.go`: `handleCreateTask` namespaces a caller-supplied key
  as `task:<workspaceId>:<appId>:<userId>:<key>` before reserving the task hold, the
  same isolation rule request holds already use. A generated key (no caller key) keeps
  its existing `task:<uuid>` form.
- Rows created before this change stored the raw key. `findLegacyTaskHold` looks up a
  legacy task hold for the same Workspace, App and user only: a matching retry still
  returns that original task, a different budget under the same key still conflicts
  with 409 `idempotency_key_conflict`, and another caller's row no longer blocks this
  caller because its new scoped key is independent.
- `internal/gateway/task_idempotency_scope_test.go`: new cross-App scope test and
  `TestLegacyRawTaskKeyStaysScopedToOriginalCaller` for pre-upgrade rows.
- `README.md`, `README.zh-CN.md`: state that a task `idempotency_key` is scoped to the
  calling Workspace, App and user.
- No schema migration; pricing, hold amounts and ledger-entry semantics unchanged.
  Rollback: revert this commit.

## Verification (clone of the branch with final files)

Targeted tests:

```
TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch          PASS
TestReusedQuotaCoveredRequestIdempotencyKeyIsRejectedWithoutSecondDispatch PASS
TestTaskIdempotencyKeyIsScopedToCallerAcrossApps                        PASS
TestLegacyRawTaskKeyStaysScopedToOriginalCaller                         PASS
```

Full checks:

```
gofmt -l .                                              # empty
go vet ./...                                            # ok
staticcheck ./...                                       # ok
TEST_DATABASE_URL=…/soloapi_full_taskkey_0101 go test -race -p 1 -count=1 ./...
# 14 packages with tests pass, exit 0
SMOKE_DATABASE_URL=…/soloapi_smoke_taskkey_0101 SMOKE_EXPECTED_DATABASE=soloapi_smoke_taskkey_0101 \
  SMOKE_PORT=18185 SMOKE_UPSTREAM_PORT=18196 ./scripts/acceptance-smoke.sh
# RESULT: all acceptance checks passed
```

After the fix, the second App's task with the shared key returns 201 with a distinct
task ID, each wallet reserves exactly its own budget, App 2 cannot complete App 1's
task (404), completing each task releases its own hold, and both wallets reconcile.

## Limitations

- A caller-supplied key is now interpreted inside the caller's namespace; changing the
  key text (for example rename) is still a new request. Pre-upgrade tasks are found
  only by their raw key for their original caller; a different caller using the same
  raw key gets a new scoped task as intended.
- No web assets changed; CI `web-build` and `browser-e2e` cover them.
- Media/video endpoint replay assertions and a live Docker Compose boot check remain
  the next unverified items.
