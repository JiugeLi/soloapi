# SoloAPI health check — 2026-12-16

Baseline `main` at `13eea4d`, with the 2026-12-15 follow-ups (PR #8 charge headers and
static gates, PR #9 smoke failure guard) still open. This pass closes the remaining
operability finding from the [2026-12-14 review](2026-12-14-agents-gap-analysis.md):
recorded zero upstream cost was presented as known cost, so an installation without
procurement prices reported a 100% margin.

## Verdict

`AGENTS.md` requires operators to "Separate customer revenue, prepaid credit, wallet
debits, upstream cost and estimates" and to "Never count a top-up twice or present
missing costs as zero." Before this change, every metered path computed
`cost_nano_usd = 0` whenever no procurement price was configured, and the analytics
overview, hourly rollups and the Admin console presented that zero as `$0` cost and a
full-margin profit.

The gateway now records whether the upstream cost was priced. Cost is *known* only when
the request settled against configured procurement pricing: a route-level
`procurement_{input,output,cache_read,cache_write}_nano_usd` or capability
`procurement_nano_usd` for models, or capability `procurement_nano_usd` for media,
audio and video. Requests that failed or were rejected before pricing a charge keep a
known zero, because they record no billable upstream cost by contract. Every read path
that sums cost exposes how many requests had unknown cost, and the console labels them
instead of showing a fabricated margin.

| Previous item | Status today |
| --- | --- |
| Missing upstream cost presented as zero (P0/P2) | **Fixed**: `cost_known` on `request_logs` and `video_jobs`, `unknown_cost_requests` on rollups/log summary/overview |
| B-06 login attempt limiting | Open |
| B-07 bearer token in `localStorage` | Open |
| B-09 Compose Redis profile / core healthcheck | Open |
| Optional charge header on `/v1/videos/{id}/content` | Open |

## Fixed in this PR

**Schema (additive, `migrations/0015_request_cost_known.sql`).**
- `request_logs.cost_known BOOLEAN NOT NULL DEFAULT false`; existing rows with
  `cost_nano_usd > 0` are backfilled to `true`, zero-cost rows stay `false` because the
  migration cannot distinguish "free" from "price not configured".
- `video_jobs.cost_known BOOLEAN NOT NULL DEFAULT false`; same backfill.
- `usage_hourly_rollups.unknown_cost_requests BIGINT NOT NULL DEFAULT 0`; the existing
  rebuild scheduler recomputes buckets from `request_logs`, so no data migration is
  required.

**Gateway (`internal/gateway`).** `hasProcurementPricing` decides whether a capability
or selected route has procurement pricing. `calcProcurementCost` and
`finalizeBillingAndLog` use it; `enqueueLog`/`enqueueLogFull` carry `costKnown` into the
request log; image, speech, transcription and video paths record
`effCap.ProcurementNanoUSD > 0` (the video job JSON also exposes `cost_known`). Error
and rejection paths record a known zero.

**Analytics (`internal/analytics`, `internal/account`).**
- `RequestLog.cost_known` is persisted through `CopyFrom`, the row insert, the outbox
  payload and every list/detail/export query; CSV export adds a `cost_known` column.
- `GET /api/v1/request-logs` summary adds `unknown_cost_requests` and `cost_complete`.
- `usage_hourly_rollups` stores and returns `unknown_cost_requests` per bucket and in
  `RollupRebuildResult`.
- `/api/v1/analytics/overview` adds `unknown_cost_requests`, `cost_complete` and a
  formula note that cost is a lower bound while unknown-cost requests exist; the profit
  formula string keeps its existing arithmetic (numeric fields are unchanged for
  existing clients).

**Console (`web/app/pages/admin`).**
- Overview: cost card and profit card show an amber note with the unknown-cost request
  count; rollup rows show per-bucket unknown counts.
- Request logs: summary note, per-row "Unknown" in place of profit when
  `cost_known === false`, and a detail label explaining the missing upstream cost price.

**Docs.** `README.md` and `README.zh-CN.md` describe the flag, the new fields and the
migration range (`0001`–`0015`).

## Compatibility and rollback

- All API changes are additive. `cost_nano_usd`, `profit_nano_usd`, rollup sums and
  ledger reconciliation keep their prior values and shapes; clients that ignore the new
  fields behave as before. The CSV export gains one column.
- `cost_known` defaults to `false` for any future writer that does not set it, so an
  unknown cost fails safe rather than being reported as known.
- Rollback: revert the code commits. Leaving the additive columns in place is harmless;
  revert the migration only together with the code if the schema must be rolled back.

## Verification for this PR

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, on a fresh clone of this branch
(`git init` + `fetch --depth 1` + `checkout FETCH_HEAD`), disposable databases only:

- `gofmt -l` on the touched Go files — empty. The pre-existing formatting drift on
  untouched `main` files is handled by the still-open PR #8; this branch formats every
  Go file it edits.
- `go vet ./...` — clean, exit 0.
- Targeted tests (`-p 1`) — pass:
  - `TestGatewayCostKnownTracksProcurementPricing`: unpriced model logs
    `cost_known=false, cost=0`; priced route logs `cost_known=true, cost=2_000_000`.
  - `TestMediaCostKnownTracksProcurementPricing`: image capability without
    `procurement_nano_usd` logs unknown; with it logs known cost `20_000_000`.
  - `TestDurableVideosLifecycleRestartAndDeletion`: queued video job without
    procurement price exposes `cost_known=false`.
  - `TestUnknownCostExposedInLogsRollupsAndOverview`: log summary
    (`unknown_cost_requests=1`, `cost_complete=false`), CSV header, rollup bucket and
    rebuild result, and overview all report the single unknown-cost request.
  - `TestHourlyRollupsIdempotentRebuildAndMultiCurrencyOverview` extended to assert
    `unknown_cost_requests=0` and `cost_complete=true` when every log is priced.
- Full suite: `TEST_DATABASE_URL=…/soloapi_audit_test go test -race -p 1 -count=1 ./...`
  — every package passes, exit 0 (`internal/gateway` 35.1s).
- `SMOKE_DATABASE_URL=…/soloapi_smoke ./scripts/acceptance-smoke.sh` —
  `RESULT: all acceptance checks passed`.
- Web: `npm ci`, `npm run typecheck`, `npm run generate` — pass.

## Next highest-value gaps

1. **B-06 (P2)** Login attempt limiting on `/api/v1/auth/login` (shared counter or
   PostgreSQL lockout window).
2. **B-07 (P2)** Move SPA bearer tokens out of `localStorage` to `HttpOnly` cookies
   with CSRF handling.
3. **B-09 (P3)** Compose Redis profile pairing and `soloapi-core` healthcheck.
4. **Optional** charge header on `GET /v1/videos/{id}/content`.
