# SoloAPI health check — 2026-12-17

Baseline `main` at `109807d` (PR #10 and PR #11 merged on 2026-12-17 01:0x–01:2x UTC).
One pull request is open on top of that baseline: #12 (`fix/console-login-guards`,
opened 01:43Z), which adds login attempt limiting (B-06) and production workspace
selection checks. This pass does not touch `internal/auth`, `migrations/0016`,
`web/app/composables/useSoloApi.ts` or `AGENTS.md`, so it does not overlap or duplicate
PR #12.

This pass closes the two remaining small operability findings from the
[2026-12-16 review](2026-12-16-health-check.md):

- `GET /v1/videos/{id}/content` had no charge header, so a client downloading a finished
  video had to query the job or the request log to learn what it was debited.
- Docker Compose `--profile redis` started a Redis container that Core never addressed
  unless the operator also exported `REDIS_URL`, `soloapi-core` had no `healthcheck`, and
  `soloapi-web` started proxying to Core before it had finished booting or running
  migrations.

## Verdict

| Previous item | Status today |
| --- | --- |
| B-06 login attempt limiting | Open on `main`; addressed separately by open PR #12 |
| B-07 bearer token in `localStorage` | Open (`web/app/composables/useSoloApi.ts` only) |
| B-09 Compose Redis profile / Core healthcheck | **Fixed in this PR** |
| Optional charge header on `GET /v1/videos/{id}/content` | **Fixed in this PR** |

## Fixed in this PR

**Gateway (`internal/gateway/videos.go`).** `handleGetVideoContent` calls the existing
`setChargeHeaders(w, job.ChargeNanoUSD, 0)` after the job is known to be `completed` and
before the 200 response is written. A completed job has already settled
(`finalizeVideoJob` sets `settled_at` and settles the hold when the status becomes
`completed`), and `ChargeNanoUSD` is the amount debited, so the download reports the
same integer nano-USD that `GET /v1/videos/{id}` returns in `charge_nano_usd`. No header
is added for 409 (not ready), 404 (not visible to the caller) or 502 (upstream error)
responses, and the body stream is unchanged.

**Compose (`deploy/docker-compose.yml`, `deploy/docker-compose.redis.yml`).**
- `soloapi-core` gains a `healthcheck` that requests `/healthz` with the base image's
  BusyBox `wget`. `/healthz` pings PostgreSQL, so an unreachable database keeps Core
  unhealthy.
- `soloapi-web` now depends on `soloapi-core` with `condition: service_healthy`, so the
  Caddy proxy starts only once Core answers `/healthz`.
- `redis` gains a `redis-cli ping` healthcheck.
- New `deploy/docker-compose.redis.yml` override sets `REDIS_URL` to
  `redis://redis:6379/0` (overridable via `${REDIS_URL}`) on `soloapi-core` and makes
  Core wait for a healthy Redis. Compose cannot read the enabled profile during
  interpolation, so the pairing lives in an override file:
  `docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.redis.yml --profile redis up -d --build`.
  Using the override without `--profile redis` fails fast with
  `service "soloapi-core" depends on undefined service "redis"` instead of silently
  running without Redis coordination.

**Docs.** `README.md` and `README.zh-CN.md` replace the Redis command (which relied on a
shell-exported `REDIS_URL`) with the override command, describe the Core healthcheck and
the web dependency, and state that a completed video download reports
`X-SoloAPI-Charge-Nano-USD`.

## Compatibility and rollback

- Video content download responses keep their status codes, headers (`Content-Type`) and
  body stream; one header is added on 200 for completed jobs with a positive charge. A
  zero-charge completed job sends no header, matching the buffered model/media contract.
- The base Compose file still starts without Redis; the override file is opt-in. An
  existing operator who exported `REDIS_URL=redis://redis:6379/0` and used
  `--profile redis` still gets the same value from the override.
- Rollback: revert the two code commits. No schema, migration or API payload changes.

## Verification for this PR

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, against a fresh clone of this branch
(`git init` + `fetch --depth 1` + `checkout FETCH_HEAD`), disposable databases only
(`soloapi_audit_test`, `soloapi_smoke`):

- `gofmt -l .` — empty; `go vet ./...` — clean; `staticcheck ./...` (2025.1.1) — clean.
- `TestDurableVideosLifecycleRestartAndDeletion` (`-race`, targeted) — pass. The test now
  also asserts the 200 response from `GET /v1/videos/{id}/content` carries
  `X-SoloAPI-Charge-Nano-USD: 200000000` for a settled 4-second job.
- Full suite: `TEST_DATABASE_URL=…/soloapi_audit_test go test -race -p 1 -count=1 ./...`
  — all 13 packages with tests pass, exit 0.
- `SMOKE_DATABASE_URL=…/soloapi_smoke ./scripts/acceptance-smoke.sh` —
  `RESULT: all acceptance checks passed`.
- Compose config: `docker compose -f deploy/docker-compose.yml config` resolves the Core
  healthcheck and the `soloapi-web` → `soloapi-core` `service_healthy` dependency; with
  the override and `--profile redis`, `REDIS_URL` resolves to `redis://redis:6379/0`,
  Core depends on healthy `redis` and `postgres`, and `redis` keeps its `redis-cli ping`
  healthcheck. Override without the profile exits 1 with the dependency error above.
- Healthcheck command: executed inside `alpine:3.21` (the Core runtime base) against a
  local HTTP endpoint — exit 0 for HTTP 200, exit 1 for HTTP 503.
- Not verified in-session: a live `docker compose up --build postgres soloapi-core` was
  attempted on the verification host, but Docker Hub layer pulls ran at roughly
  50–100 KB/s and the build did not finish; it was stopped and cleaned up. The
  `soloapi-web` start ordering through Caddy therefore rests on Compose config resolution
  and the healthcheck exit-code check above, not on a completed stack boot.

## Next highest-value gaps

1. **B-07 (P2)** Move the SPA session token out of `localStorage` (`useSoloApi.ts` is the
   only reader/writer). Issue an `HttpOnly; Secure; SameSite=Lax` session cookie on login,
   accept it in `RequireAuth` alongside `Authorization: Bearer` (CLI unchanged), require a
   double-submit CSRF token on cookie-authenticated state-changing requests, and update
   the Playwright suite accordingly. Touches `internal/auth`, `web/app/composables` and
   `scripts/test-browser-e2e.mjs`; defer until PR #12 has merged to avoid conflicts there.
2. **B-06** Land PR #12 (login throttling) and re-verify its 429 behavior on a staging
   instance.
3. Complete one live Compose boot on a host with fast registry access to confirm the
   `soloapi-web` waits-for-healthy-Core ordering through Caddy end to end.
