# Console session cookie and CSRF guard (2026-12-27)

- **Baseline**: `main@064b61e` (PR #21 open, untouched; no merged changes since).
- **Branch**: `audit/spa-httponly-session-authority` — `2946aae` (repro test), `7e240dd` (Core fix),
  `ba340fc` (SPA + E2E script), `d82c0d6` (docs), then this record.
- **Environment**: fresh clone of the pushed head on `jiuge@100.80.0.7` (Go 1.24.4, PostgreSQL 18.7,
  Node 22, system Chromium), disposable databases only.

## Finding (B-07)

The browser console stored its session bearer token in `localStorage`
(`soloapi_session_token`, written by `useSoloApi.ts` `setToken`) and replayed it as
`Authorization: Bearer` on every API call. Any script running in the console origin (a
third-party asset, an injected page, a dependency) could read that token and reuse the
session from outside the browser for its full 30-day lifetime. Core also had no way to
tell a same-origin console call apart from a cross-site request that merely carried a
session credential.

## Reproduction on the baseline

`internal/auth/session_cookie_test.go::TestSessionCookieIsHttpOnlyAndGuardsCookieWrites`
on `2946aae` (test only, baseline code):

```
=== RUN   TestSessionCookieIsHttpOnlyAndGuardsCookieWrites
    session_cookie_test.go:90: setup init: response did not set the soloapi_session cookie (Set-Cookie=[])
--- FAIL: TestSessionCookieIsHttpOnlyAndGuardsCookieWrites (0.80s)
```

Baseline browser behaviour: `scripts/test-browser-e2e.mjs` asserted the token was present
in `localStorage` (`Missing owner token in localStorage`) and used `Authorization: Bearer`
for its follow-up API calls; `useSoloApi.ts` restored `token` from `localStorage` on load.

## Change

Core (`internal/auth/session_cookie.go`, `handler.go`, `auth.go`, `cmd/server/main.go`):

- `POST /api/v1/setup/init`, `/api/v1/auth/register` and `/api/v1/auth/login` now also set
  `Set-Cookie: soloapi_session=<token>; Path=/; HttpOnly; SameSite=Lax; Max-Age=2592000`
  (30 days, matching the session TTL). `Secure` is added when the request is TLS or carries
  `X-Forwarded-Proto: https`, so plain-HTTP local installs can still store it.
- `POST /api/v1/auth/logout` expires the same cookie.
- `RequireAuth` reads the session from `Authorization: Bearer` first, then from the cookie.
  A bearer header always wins, so API clients are never treated as cookie-authenticated.
- Cookie-authenticated state-changing requests (`POST`/`PATCH`/`PUT`/`DELETE`) must send
  `X-SoloAPI-CSRF: 1`; otherwise Core returns `403 csrf_required` without revoking the
  session. Safe methods and bearer clients are exempt. `X-SoloAPI-CSRF` was added to the
  CORS allowed-header list.
- The JSON `token` field and bearer authentication are unchanged for CLI, SDK and test
  clients. No schema migration, pricing or ledger semantics change.

Console (`web/app`): `useSoloApi.ts` no longer reads, writes or sends the token; `token` /
`setToken` became a non-credential `signedIn` flag (`markSignedIn`), `api()` sends
`credentials: 'same-origin'` plus `X-SoloAPI-CSRF: 1`, layouts validate the session through
`/api/v1/auth/me` instead of a local token, and the two request-log export buttons dropped
their manual `Authorization` header. `scripts/test-browser-e2e.mjs` now reads the cookie
from the browser context, asserts it is `HttpOnly` and that `localStorage` holds no token,
and authenticates its Node-side API calls with the cookie plus header.

Docs: `README.md`, `README.zh-CN.md` (session cookie contract) and `SECURITY.md`.

Rollback: revert the Core commit (`7e240dd`) and the SPA/E2E commit (`ba340fc`) together;
the test and docs commits are harmless when reverted last.

## Verification (fresh clone of `d82c0d6`)

```
gofmt -l .                      # empty
go vet ./...                    # ok
staticcheck ./...               # ok
CGO_ENABLED=1 TEST_DATABASE_URL=…/soloapi_cookie_full_1227 go test -race -p 1 -count=1 ./...
```

All packages passed (auth 18.2s, account 31.6s, gateway 40.8s, payment 31.4s, deploy 21.8s,
reference-journeys 5.1s, and the rest), including the new
`TestSessionCookieIsHttpOnlyAndGuardsCookieWrites` and the existing disabled-App, session and
recovery tests. The full suite ran without `TEST_REDIS_URL` (Redis is optional coordination).

```
SMOKE_EXPECTED_DATABASE=soloapi_cookie_smoke_1227 SMOKE_DATABASE_URL=…/soloapi_cookie_smoke_1227 \
  SMOKE_PORT=18185 SMOKE_UPSTREAM_PORT=18196 ./scripts/acceptance-smoke.sh
# RESULT: all acceptance checks passed
```

```
cd web && npm ci && npm run typecheck && npm run generate
TEST_DATABASE_URL=…/soloapi_cookie_e2e_1227 E2E_API_PORT=18191 E2E_WEB_PORT=18192 npm run test:e2e
# [e2e] All Playwright desktop/mobile, two-tab isolation, and stale-search assertions PASSED!
```

The browser run used real Chromium against the built SPA and a real Core (`ENV=prod`): first-run
setup wizard, refresh persistence, every admin and portal screen, two-tab workspace isolation,
out-of-order log search, and invitation acceptance all passed with the cookie session and no
token in `localStorage`.

## Limitations

- The CSRF header is a fixed marker (`1`), not a per-session secret. It blocks simple cross-site
  form posts together with `SameSite=Lax`; a same-site attacker that can run script already
  shares the origin. Cross-origin credentialed CORS is not enabled by Core.
- The cookie name and path are installation-wide (`soloapi_session` on `/`); Apps served from
  the same origin share one console session, as they did with `localStorage`.
- The JSON `token` field is still returned to non-browser callers by design, so a deployment
  that POSTs credentials from a third-party page keeps the old exposure; only the console
  stopped persisting it.
- `X-Forwarded-Proto` is trusted for the `Secure` flag only; a forged value can at most make a
  client drop its own cookie.
- No automated check verifies cookie attributes for the deployed reverse-proxy topology, and
  the browser E2E suite was run on a disposable local database, not against a TLS deployment.

## Next highest-value gaps

1. Per-session CSRF token (double-submit) if deployments ever allow same-site subdomains to
   share the console origin.
2. Live Compose boot check (`docker compose up`) still config-verified only.
