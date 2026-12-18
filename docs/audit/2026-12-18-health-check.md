# SoloAPI health check — 2026-12-18

Baseline `main` at `109807d` (PR #10 and PR #11 merged). Three PRs are still open and
untouched by this change: #12 (`fix/console-login-guards`, login throttling and
workspace selection), #13 (`audit/video-charge-header-and-compose-operability`), and
#14 (`test/order-funded-reference-delivery`).

## Verdict

`AGENTS.md` asks "Who can use this App?" to be provable across allowed and denied
operations, and treats removal/disablement as a lifecycle action that preserves
historical evidence. An App can be disabled from the Admin console
(`PATCH /api/v1/workspaces/{workspaceId}/apps/{appId}` with `{"status":"disabled"}`),
and `main` enforced that status for gateway API keys (`AuthenticateAPIKey`) and the
App runtime token (`requireRuntimeToken`) only.

An App marked `disabled` therefore still accepted:

- existing portal sessions (`GET /api/v1/auth/me`, API-key management, billing and
  admin calls through `RequireAuth`);
- new logins and registrations into that App;
- password-reset requests and resets for that App's users.

A Workspace admin who disabled a product to stop access after an incident still left
its portal fully usable. Reproducing this on unmodified `main` returned `200` with the
user payload for the disabled App's session.

## Fixed in this PR

**App status is checked wherever a portal identity is created or validated**
(`internal/auth`):

- `AuthenticateSession` joins `apps` and returns a new `ErrAppDisabled` when the
  session's App is not `active`. Disabling is evaluated per request, so it takes
  effect immediately without deleting rows; re-enabling restores the same sessions.
- `Login` joins `apps` and refuses a correct password with `ErrAppDisabled`.
- `Register` verifies the target App is active before hashing or inserting.
- `RequestPasswordReset` and `ResetPassword` return `ErrAppDisabled` without queueing
  email or mutating credentials.
- HTTP mapping: `RequireAuth` returns `403 app_disabled` for a disabled-App session;
  register, login, password-reset request and reset map the same error to
  `403 app_disabled` with the message `app is disabled`. Existing disabled-user and
  invalid-credential responses keep `401`.

Gateway keys and runtime tokens already returned `401` for a disabled App; that
behavior is unchanged. The built-in SoloMux App remains non-disableable via the API.

**Tests** (`internal/auth/app_status_test.go`): registers a user in a second App,
disables it, asserts `403 app_disabled` for the existing session, login, registration,
password-reset request (no email queued) and password reset; asserts users, wallets and
sessions are preserved; asserts the default SoloMux App in the same Workspace keeps
working; re-enables the App and asserts sessions, login and registration recover.

**Docs** (`README.md`, `README.zh-CN.md`): document what disabling a non-default App
blocks and that historical rows are retained. No schema, migration or payload shape
changed.

## Compatibility and rollback

- Additive error contract: a disabled App now returns `403` with error code
  `app_disabled` where it previously returned success or `401`. No active-App path is
  affected. Clients that ignore the error body see a non-2xx status.
- Rollback: revert the single code commit; no migration is involved, so existing data
  is unaffected.

## Verification for this PR

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, on fresh clones (`git init` +
`fetch --depth 1` + `checkout FETCH_HEAD`), disposable databases only:

- Baseline reproduction: fresh clone of `main@109807d` plus the new test file only —
  `TestDisabledAppBlocksPortalAccessAndPreservesHistory` fails with
  `disabled app existing session: expected 403, got 200` and the disabled App's user
  payload.
- Branch (fresh clone of the pushed branch): `gofmt -l .` empty; `go vet ./...` clean;
  `staticcheck ./...` clean.
- Targeted: `internal/auth` tests with `-race -p 1` pass (13.3s), including the new
  test (5.6s), migration upgrade test and recovery test.
- Full suite: `TEST_DATABASE_URL=…/soloapi_audit_test go test -race -p 1 -count=1 ./...`
  — every package passes, exit 0 (`internal/gateway` 35.0s, `internal/payment` 20.9s).
- `SMOKE_DATABASE_URL=…/soloapi_smoke ./scripts/acceptance-smoke.sh` —
  `RESULT: all acceptance checks passed`.
- Web not rebuilt: no file under `web/` changed.

## Next highest-value gaps

1. **B-07 (P2)** Move SPA bearer tokens out of `localStorage` to `HttpOnly` cookies
   with CSRF handling. Deferred again because open PR #12 rewrites the same
   `web/app/composables/useSoloApi.ts` header/token flow and edits `internal/auth`.
2. **B-06 (P2)** Review and land PR #12 (login limiting); verify `429` and the lockout
   window on a staging instance.
3. **Compose boot check** Run `docker compose up --build` on a host with normal image
   pull speed to verify the Core healthcheck/Web start ordering from PR #13 live.
4. **Second App update isolation** Add an acceptance case that updates/rotates one App
   while the other keeps serving, closing the remaining row of the `Second App`
   acceptance scenario if not already covered by PR #14.
