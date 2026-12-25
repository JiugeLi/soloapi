# SoloAPI health check — 2026-12-25

- **Baseline**: `origin/main` at `109807d`; open PRs #12–#18 left untouched.
- **Branch**: `audit/subscription-invoice-atomic-settlement`, commit `4b9583b`.
- **Environment**: Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, disposable databases only.

## Gap

A paid membership invoice (`invoice.paid` / `invoice.payment_succeeded`) must grant the plan's included wallet credit and monthly request quota. `settleSubscriptionInvoicePaid` previously claimed the invoice and activated the subscription in one transaction, then credited the wallet and created the quota grant in separate calls after that commit:

- If the wallet credit failed (transient database error or process stop), the invoice stayed recorded as paid and the subscription became `active`. Replaying the same invoice hit `already_settled` and returned success without ever granting the monthly credit or quota.
- If the credit succeeded and quota grant creation failed, the customer kept the wallet credit but the invoice was already claimed, so a retry never created the quota. The partial state was permanent.

## Reproduction (baseline `109807d`, new tests only)

`internal/payment/subscription_invoice_atomic_test.go` injects a PostgreSQL trigger that fails one settlement step, then retries the same Stripe invoice after the failure is removed.

- Credit failure: `invoice retry lost monthly entitlement: balance=0 grants=[]`
- Quota failure: `failed settlement partially applied: balance=20000000000 grants=0`

## Change

- `internal/payment/subscriptions.go`: `settleSubscriptionInvoicePaid` now runs the invoice claim, subscription activation, wallet credit and quota grant creation in one PostgreSQL transaction. The credit uses `billing.ApplyBalanceTx` with the same deterministic `sub_invoice:<provider>:<invoice>` idempotency key, so a retry after rollback applies it once. Duplicate deliveries for a settled invoice still short-circuit on `ON CONFLICT DO NOTHING`.
- `internal/billing/quotas.go`: extracted `createQuotaGrant` and exported `CreateQuotaGrantTx(ctx, tx, in)`; `CreateQuotaGrant` keeps the existing pool behavior.
- `internal/payment/subscription_invoice_atomic_test.go`: covers both failure points; asserts no partial balance or grant remains after failure, the retry delivers exactly one `$20` credit and one 10-request grant, and a further duplicate delivery grants nothing extra.
- `README.md` / `README.zh-CN.md`: document the atomic settlement and retry behavior.

No schema migration; existing subscription lifecycle behavior and ledger entry shape are unchanged.

## Verification

- Baseline `109807d` with the new test only: both tests fail as shown above.
- Pushed head `4b9583b` on a fresh clone:
  - `gofmt -l .` empty; `go vet ./...` clean; `staticcheck ./...` (2025.1.1) clean.
  - `go test -race -p 1 -count=1 ./...` on `soloapi_full_sub_1225`: all 13 packages with tests pass, exit 0.
  - `SMOKE_PORT=18085 SMOKE_UPSTREAM_PORT=18096` with `SMOKE_EXPECTED_DATABASE=soloapi_smoke_sub_1225`: `RESULT: all acceptance checks passed` (default port 18080 is held by an unrelated container on the shared host).
- Not run: live Stripe calls, `web/` build and browser E2E (no frontend changes).

## Rollback

Revert `4b9583b`. No data migration is involved; already-settled invoices keep their existing rows.

## Next gap

Open PRs #12–#18 still cover login throttling/localStorage, video charge + compose boot, order-funded reference journey, disabled App access, refund guards, deployment recovery and invitation owner protection. Operator reconciliation of older partially settled invoices is not added here.
