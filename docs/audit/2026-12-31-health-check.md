# Gateway request Idempotency-Key reuse on quota-covered calls (2026-12-31)

- **Baseline**: `main@064b61e` + PR #21 head `ffdff849` (`audit/gateway-request-idempotency-key-reuse`).
- **Environment**: fresh clone on `jiuge@100.80.0.7` (Go 1.24.4, PostgreSQL 18.7), disposable databases only.

## Finding

PR #21 rejects a replayed gateway request `Idempotency-Key` by setting
`ReserveInput.RejectExisting` on wallet holds. A model request that is paid by a
request-quota grant never creates that wallet hold: it reserves a `quota_holds` row
with key `quota:<reserve key>`. `billing.ReserveQuota` returned an existing active
quota hold and silently ignored an existing settled or released one, returning
`(nil, nil)` so the gateway fell through to a fresh wallet hold.

Replaying the `Idempotency-Key` of a settled quota-covered request therefore:

1. returned `200` and dispatched the upstream a second time,
2. did not consume a second grant unit,
3. created and settled a new wallet hold, debiting the wallet for a call the public
   README said would be rejected with `409 idempotency_key_reused`.

This contradicts the documented single-hold rule and the acceptance scenario
"replay the same operation; verify the documented final state, charge and release
exactly once". The same gap returned the existing active hold for concurrent
duplicates, which could dispatch twice against one hold.

## Reproduction on the baseline

Test `TestReusedQuotaCoveredRequestIdempotencyKeyIsRejectedWithoutSecondDispatch`
(`internal/gateway/idempotency_key_test.go`) grants three request-quota units, sends
one chat call with `Idempotency-Key: quota-retry-k1`, replays the same key, then sends
a fresh key `quota-retry-k2`.

On `ffdff849` with the test only:

```
=== RUN   TestReusedQuotaCoveredRequestIdempotencyKeyIsRejectedWithoutSecondDispatch
    idempotency_key_test.go:184: replayed key: got 200 {"id":"chatcmpl-quota-idem",...}, want 409 idempotency_key_reused
--- FAIL: TestReusedQuotaCoveredRequestIdempotencyKeyIsRejectedWithoutSecondDispatch (0.72s)
```

Disposable database state immediately after the failed replay (first call only was
expected):

```
balance_nano_usd = 9,998,000,000   (10 USD wallet minus a 2,000,000 nano-USD replay debit)
quota_grants: used_count = 1, reserved_count = 0, limit_count = 3
```

The upstream was hit twice; the replay charged the wallet while the quota counter
stayed at one.

## Change

- `internal/billing/quotas.go`: `ReserveQuota` returns the new `ErrQuotaKeyReused`
  whenever a row with the key already exists (active, settled or released) instead of
  handing back the active hold or returning `(nil, nil)`. The key still embeds
  workspace, App and user through `quota:reserve:<ws>:<app>:<user>:<key>`.
- `internal/gateway/gateway.go`: the quota reservation error goes through
  `writeReserveBudgetError`; `ErrQuotaKeyReused` maps to `409 idempotency_key_reused`
  like the wallet-hold error.
- `README.md`, `README.zh-CN.md`: state that the rule also applies when a request-quota
  grant pays for the call (no second grant unit, no wallet fallback).
- No schema migration, pricing or ledger semantics change. Rollback: revert this
  commit.

## Verification (fresh clone with the final files)

```
gofmt -l .                                              # empty
go vet ./...                                            # ok
staticcheck ./...                                       # ok
TEST_DATABASE_URL=…/soloapi_full_idem_quota_1231 go test -race -p 1 -count=1 ./...
# 14 packages with tests pass, exit 0
SMOKE_DATABASE_URL=…/soloapi_smoke_idem_quota_1231 SMOKE_EXPECTED_DATABASE=soloapi_smoke_idem_quota_1231 \
  SMOKE_PORT=18185 SMOKE_UPSTREAM_PORT=18196 ./scripts/acceptance-smoke.sh
# RESULT: all acceptance checks passed
```

After the fix both `TestReusedRequestIdempotencyKeyIsRejectedWithoutSecondDispatch`
and `TestReusedQuotaCoveredRequestIdempotencyKeyIsRejectedWithoutSecondDispatch`
pass, as does `TestQuotaGrantReserveSettleAndReleaseInGateway`: the replay returns
`409` without a charge header, upstream hits stay at one, the grant stays at
used=1/reserved=0/limit=3, the wallet stays untouched at 10 USD with no reservation,
and the fresh key consumes the next grant unit (used=2) with wallet reconciliation
clean.

## Limitations

- Replay returns `409 idempotency_key_reused`; the original response body is not
  cached for replay.
- Media and video endpoints still do not consume request-quota grants; PR #21's
  wallet-hold guard applies to them, and their replay cases remain unasserted.
- No web assets changed; CI `web-build` and `browser-e2e` cover them.

## Next highest-value gaps

1. Add replay assertions for image, speech, transcription and video endpoints.
2. Live Docker Compose boot check (only config-verified so far).
