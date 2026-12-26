# Gateway request Idempotency-Key reuse check (2026-12-26)

- **Baseline**: `main@064b61e` (PR #20 merged #12–#19; no open PRs at the start of this pass).
- **Branch**: `audit/gateway-request-idempotency-key-reuse` (`aa72715` repro test, `7e44748` fix, then this record).
- **Environment**: fresh clone of the pushed head on `jiuge@100.80.0.7` (Go 1.24.4, PostgreSQL 18.7), disposable databases only.

## Finding

A gateway model, media or video request may send `Idempotency-Key`. The gateway uses it as the
wallet-hold reservation key (`reserve:<workspace>:<app>:<user>:<key>`). `billing.Reserve`
returned any existing hold for that key, including one that had already settled or been
released. Replaying the completed request therefore:

1. passed the reservation step with the old hold,
2. dispatched a second real upstream call,
3. settled nothing (`settleHoldTx` is a no-op once the hold is `settled`), but returned the
   old hold's `ActualNanoUSD`,
4. wrote a second `request_logs` row and `X-SoloAPI-Charge-Nano-USD` header claiming a debit
   that never happened.

The wallet was debited once while request logs over-reported charges, so the operator could
not reconcile logs to the ledger, and the customer received extra metered calls free.

## Reproduction on the baseline

Test `TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch`
(`internal/gateway/idempotency_key_test.go`) sends one buffered chat request with
`Idempotency-Key: retry-k1`, replays the identical request with the same key, then sends a
third request with a fresh key. Expected: the replay is rejected with `409
idempotency_key_reused` before any upstream call or debit; two billed calls, two logs, and
logged charges equal the wallet spend. `POST /v1/tasks` with the same `idempotency_key` must
still return the same task.

On `aa72715` (test only, baseline code):

```
=== RUN   TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch
    idempotency_key_test.go:65: replayed key: got 200 {...}, want 409 idempotency_key_reused
--- FAIL: TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch (0.54s)
```

Snapshot of the same flow on the unchanged baseline:

```
codes=200,200,200 headers="2000000","2000000","2000000" upstream_hits=3 wallet_spent=4000000 logged_calls=3 logged_charges=6000000
```

The replay returned `200`, reported a `2,000,000` nano-USD charge in the header, made the
upstream return a third response, and left three logs summing to `6,000,000` while the
wallet (and ledger) only ever debited `4,000,000`.

## Change

- `internal/billing/billing.go`: new `ErrHoldKeyReused` and `ReserveInput.RejectExisting`.
  When set, `Reserve` returns `ErrHoldKeyReused` instead of handing back an existing matching
  hold; a key matching a different wallet, hold type, amount or API key still returns
  `ErrHoldKeyConflict`. Default (`false`) keeps the current return-existing-hold behaviour.
- `internal/gateway/gateway.go`: `writeReserveBudgetError` maps the two errors to
  `409 idempotency_key_reused` and `409 idempotency_key_conflict` (previously `500
  reserve_failed`). Both request reservation sites (model and non-model dispatch) set
  `RejectExisting: true`.
- `internal/gateway/media.go` (images, speech, transcriptions) and `internal/gateway/videos.go`
  set `RejectExisting: true` on their request holds.
- `POST /v1/tasks` is unchanged: it still passes the default `false`, so repeating
  `idempotency_key` returns the same task. `/api/v1/app-runtime/credits/reserve` is unchanged.
- `README.md` / `README.zh-CN.md`: document the header's single-hold rule, the two `409`
  responses, and that tasks keep their idempotent retry.

No schema migration, pricing or ledger-entry semantics change; wallet and hold arithmetic is
untouched. Rollback: revert `7e44748` (the guard) and `aa72715` (the test).

## Verification (fresh clone of `7e44748`)

```
gofmt -l .                      # empty
go vet ./...                    # ok
staticcheck ./...               # ok
TEST_DATABASE_URL=…/soloapi_full_idem_1226 go test -race -p 1 -count=1 ./...
```

All 14 packages with tests pass (including `cmd/cli`, `cmd/server`,
`examples/reference-journeys`, `internal/account`, `internal/analytics`, `internal/auth`,
`internal/billing`, `internal/capability`, `internal/deploy`, `internal/gateway`,
`internal/gateway/protocol`, `internal/payment`, `internal/redisx`); exit 0.

```
SMOKE_DATABASE_URL=…/soloapi_smoke_idem_1226 SMOKE_EXPECTED_DATABASE=soloapi_smoke_idem_1226 \
  SMOKE_PORT=18185 SMOKE_UPSTREAM_PORT=18196 ./scripts/acceptance-smoke.sh
# RESULT: all acceptance checks passed
```

Targeted test and snapshot after the fix:

```
=== RUN   TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch
--- PASS: TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch (0.59s)
codes=200,409,200 headers="2000000","","2000000" upstream_hits=2 wallet_spent=4000000 logged_calls=2 logged_charges=4000000
```

The replay is rejected before any upstream call (`upstream_hits=2`), reports no charge
header, and logs now equal the ledger spend. `internal/gateway`, `internal/billing` and
`internal/account` also passed with `-race -p 1` on a separate fresh database before the
full run.

## Limitations

- The replay receives `409 idempotency_key_reused` rather than the original response body;
  responses are not cached for replay. Callers that need retry-safe metered calls must send a
  new key, or use a task budget for multi-call work.
- The test asserts the chat path. Images, speech, transcriptions and video share the same
  `RejectExisting` flag and helper, and their existing tests pass, but no separate replay
  assertion was added for each endpoint.
- Web assets were not modified; CI's `web-build` and `browser-e2e` jobs remain the check for
  those.

## Next highest-value gaps

1. **B-07**: move SPA session bearer tokens out of `localStorage` to `HttpOnly` cookies with
   CSRF handling.
2. Add a media-endpoint replay case for the same guard, and a live Compose boot check.
