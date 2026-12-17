# SoloAPI health check — 2026-12-15

Baseline `main` at `13eea4d`, after PR #1 and the follow-up PRs #2–#7 merged. Findings
come from reviewing the new code paths and the open items left by the
[2026-12-14 review](2026-12-14-health-check.md), then executing the changes on a fresh
clone of this branch.

## Verdict

The follow-up changes hold up: bounded gzip/deflate decoding, reasoning and attachment
preservation, streaming settlement in the CLI, workspace-scoped payment method reads and
the gateway hot-path optimisations stay inside the existing contracts, and the full race
suite still passes. The remaining gaps are the ones the previous review listed at the
bottom of its sequence: client-visible money reporting on media responses, formatter and
static-analysis gates, and written security boundaries.

| Previous item | Status today |
| --- | --- |
| B-01 reference journey (artifact validation) | Closed upstream by `examples/reference-journeys` (PR #2) |
| B-02 payment trust boundary | Documented in README (EN/ZH) and SECURITY.md |
| B-03 media/video charge headers | Fixed for buffered image, speech and transcription responses |
| B-04 gofmt/staticcheck gate | Fixed: 19 drifted files formatted; both checks gate CI |
| B-05 `undercollected` not surfaced | Fixed: `X-SoloAPI-Undercollected-Nano-USD` on buffered responses |
| B-06 login attempt limiting | **Open** |
| B-07 bearer token in `localStorage` | **Open** |
| B-08 no private vulnerability channel | Fixed: `SECURITY.md` and `CONTRIBUTING.md` |
| B-09 Compose Redis profile / core healthcheck | **Open** (README command already passes `REDIS_URL`) |

## Fixed in this PR

**B-03 (P1) Buffered media responses settled without publishing the debit.**
`dispatchImageRequest`, `handleAudioSpeech` and `handleAudioTranscriptions` each call
`settleCharge`, log the result and write the upstream response, but set only
`X-Request-Id` and `X-SoloAPI-Provider`. Chat, Responses, Anthropic Messages and the
capability invoke paths already called `setChargeHeaders`. All three media paths now call
the same helper after a successful settlement.

**B-05 (P2) A capped charge hid its shortfall from the client.**
`finalizeBillingAndLog` already returned only the actual debit. It now returns the
undercollection too, and `setChargeHeaders` publishes `X-SoloAPI-Undercollected-Nano-USD`
when the wallet could not cover the computed charge (including when the capped debit is
zero). The header is positive-only and absent on a fully covered debit, so existing
clients that read only `X-SoloAPI-Charge-Nano-USD` keep working. Async video jobs keep
exposing `charge_nano_usd` on the job object; they are not buffered responses.

**B-04 (P2) No formatter or static-analysis gate.** `gofmt -l .` reported 19 of 85 Go
files. All are formatted in a separate style commit. `.github/workflows/ci.yml` now fails
the `go-test` job on gofmt drift and runs `staticcheck@2025.1.1`; the scheduled workflow
also fails on gofmt drift instead of warning. Staticcheck reported one finding, the
unused `(*Handler).enqueueLogWithAnomaly`, which is removed.

**B-08 / B-02 (P2–P3) No written security channel or trust statement.**
`SECURITY.md` documents private reporting through GitHub, the supported branch, operator
responsibilities for `MASTER_ENCRYPTION_KEY`, and the deliberate boundaries: a Workspace
with `billing:manage` supplies its own webhook secret and can credit its own wallet;
`X-SoloAPI-Workspace-Slug` is ignored under `ENV=prod`; self-hosted operators control the
database. `README.md` and `README.zh-CN.md` state the payment boundary next to the
Workspace rules, and `CONTRIBUTING.md` points contributors at `AGENTS.md` and the
disposable-database verification steps.

## Open — recommended next

**B-06 (P2) Public login has no attempt limit.** Password-recovery codes are capped at
three per 15 minutes, but `/api/v1/auth/login` still accepts unlimited attempts bounded
only by scrypt cost. Share the gateway's optional Redis-backed atomic counter or a
PostgreSQL counter keyed by Workspace, App and email with a lockout window.

**B-07 (P2) Session tokens are stored in `localStorage`.** `web/app/composables/useSoloApi.ts`
persists the bearer token where any XSS can read it. Moving to an `HttpOnly` cookie needs
CSRF handling and a change to the SPA API client; keep the CLI unaffected.

**Missing upstream cost is still presented as zero (P2, operability).** Routes without
procurement pricing record `cost_nano_usd = 0` and roll up as 100% margin. Add a
`cost_known` flag (or nullable cost) to `request_logs` and rollups and show "unknown"
instead of `$0` cost.

**B-09 (P3) Compose Redis profile needs the environment variable and a core
healthcheck.** `REDIS_URL=redis://redis:6379/0 docker compose --profile redis up` works as
documented, but `--profile redis` alone leaves `REDIS_URL` empty, and `soloapi-core` has no
healthcheck. Document the pairing in `docker-compose.yml` comments or add an override file.

**Video responses carry the charge only on the job object.** `GET /v1/videos/{id}/content`
proxies bytes after settlement; the debit is visible on the job JSON field. If clients
need a header there, return the job's charge on the content response once settled.

## Verification for this PR

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, on a fresh clone of this branch
(`git init` + `fetch --depth 1` + `checkout FETCH_HEAD`), disposable databases only:

- `gofmt -l .` — empty.
- `go vet ./...` — clean, exit 0.
- `staticcheck ./...` (2025.1.1) — clean, exit 0; baseline `main@13eea4d` reported
  `enqueueLogWithAnomaly is unused (U1000)`.
- `TEST_DATABASE_URL=…/soloapi_audit_test go test -race -p 1 -count=1 ./...` — every
  package passes; `internal/gateway` 34.1s. Baseline `main@13eea4d` also passed on the
  same host, so the new assertions are the only behavioural change.
- Targeted tests confirm the new headers: `TestGatewayUndercollectionExplicitlyRecorded`
  asserts `X-SoloAPI-Charge-Nano-USD: 2000000` and `X-SoloAPI-Undercollected-Nano-USD:
  3000000`; `TestMediaResponsesReportSettledChargeAndShortfall` asserts a covered image
  call reports `100000000` with no undercollection header, and a capped call reports a
  positive charge and shortfall summing to the computed `15 000 000 000`, leaving the
  wallet consistent with the settled debit and no residual hold.
- `SMOKE_DATABASE_URL=…/soloapi_smoke ./scripts/acceptance-smoke.sh` —
  `RESULT: all acceptance checks passed`.
- CI on the PR: gofmt, vet, staticcheck, race suite, smoke, web build and browser E2E.
- Rollback: revert the three commits; no migration is involved and no persisted shape
  changes.
