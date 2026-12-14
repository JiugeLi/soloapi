# SoloAPI health check — 2026-12-14

Audit of `main` at `17bd8cf`, the docs refresh that connects the product goals in
`AGENTS.md` to setup and verification. Findings come from static review plus targeted
greps; the changes in this PR were then executed on a disposable PostgreSQL database
(see [Verification](#verification-for-this-pr)).

The review workstation had no Go toolchain and a metered network, so the first pass
validated by reading every touched call path. The branch was afterwards built and tested
on Ubuntu 26.04 with Go 1.24.4: `go vet ./...` is clean and the full
`go test -race -p 1 -count=1 ./...` suite passes, plus 19 runtime assertions from
`scripts/acceptance-smoke.sh`.

## Verdict

The platform layer is in good shape. Ledger invariants, hold recovery, quota accounting,
multi-key failover, pinned pricing, tiered `solo-auto` routing, tenant RBAC and analytics
rollups are implemented and covered by tests. The gaps that remain are at the edges: the
unauthenticated entry points, one settlement lifecycle, and the absence of an executable
proof of the reference journey.

| AGENTS.md outcome | Status | Evidence |
| --- | --- | --- |
| First delivery from a clean checkout | Mostly | Quick start, CLI `doctor`/`chat`, Docker Compose and the setup page exist. `scripts/acceptance-smoke.sh` (added here) now proves a paid, metered delivery end to end against a disposable database, so the goal is measurable; it produces no artifact yet. |
| Repeatability on a second App | Mostly | Capability pools, per-App bindings, `price_override`, per-App budgets and App-scoped credentials exist with tenancy tests. Public register/login accepted an `app_id` from the body without checking Workspace membership (fixed here). |
| Operability | Partial | Request logs, rollups, usage anomalies, under-collection tracking and reconciliation endpoints exist. A client could not see its own charge without reading logs (fixed here); media and video responses still carry no charge. |
| "Never present missing costs as zero" | Partial | `undercollected_nano_usd` and `usage_anomaly` record capped charges. A missing-usage response still logs `cost_nano_usd = 0` rather than "unknown". |

## Findings

Severity is product impact, not exploitability alone.

### Fixed in this PR

**A-01 (P1) Public auth trusted a caller-supplied `app_id` and Workspace header.**
`handleRegister`, `handleLogin`, `handleRequestPasswordReset` and `handleResetPassword`
took `app_id` from the request body and passed it straight to `Register`/`Login`, which
key on `(workspace_id, app_id, email)`. Combined with
`X-SoloAPI-Workspace-Slug`, an anonymous caller could create an account inside another
tenant's Workspace, squat an email address there so the legitimate owner can never
register, or create a user row whose `app_id` belongs to a different Workspace than its
`workspace_id` — a Principal that mixes two tenants.
Fix: `Service.AppBelongsToWorkspace` and a rejection in all four handlers.

**A-02 (P1) The development Workspace header was honoured in production.**
`WorkspaceMiddleware` always read `X-SoloAPI-Workspace-Slug`, so in `ENV=prod` any client
could resolve another Workspace from Host alone. The web client already treats the value
as `soloapi_dev_workspace_slug`.
Fix: `SetDevWorkspaceHeaderEnabled`, disabled when `ENV=prod`; production resolves from
Host or `custom_domain` only.

**A-03 (P2) A task budget expired while the task was still working.**
`KeepRequestHoldAlive` renews `request` holds. Task holds reserved a whole multi-call run
and were never renewed, so an agent run longer than its TTL lost its remaining budget and
every later sub-call failed with `task_budget_unavailable` — the "lost work" case
AGENTS.md puts first.
Fix: each accepted sub-call slides the task hold's expiry forward 30 minutes with
`GREATEST`, never changing the reserved amount.

**A-04 (P2) A client could not see what its request cost.**
Charges were only observable in `/api/v1/request-logs`. The first-delivery outcome ends
with "can see what was charged", which forced every integrator to build an operator-scoped
log query.
Fix: buffered responses return `X-SoloAPI-Charge-Nano-USD` (integer nano-USD).

**A-05 (P1) `.env.example` shipped a working encryption key.**
The sample `MASTER_ENCRYPTION_KEY` was a valid 64-hex value. Anyone copying the file to
`.env` and deploying encrypted provider keys, payment credentials and deployment tokens
with a publicly documented key.
Fix: empty value plus generation guidance.

### Open — recommended next

**B-01 (P1) No executable reference journey.** — **closed in this PR.**
`AGENTS.md` asks for a public, deterministic document-generation example that runs two or
more metered calls under one task and validates the artifact, offline where possible.
Nothing in the repo did this, so neither the 30-minute onboarding metric nor the
acceptance matrix under "Reference journeys" could be measured or regression-tested.

`scripts/acceptance-smoke.sh` now drives the first-delivery journey against a disposable
database: `setup/init` → provider → model capability with pricing → route with
procurement cost → gateway API key → wallet credit → buffered call → task with a 2s TTL →
two sub-calls → completion. It asserts the settled debit in `X-SoloAPI-Charge-Nano-USD`,
the wallet balance after each step, that a sub-call still succeeds four seconds past the
original TTL, the tenant boundary in both directions, and the ledger invariants
(`SUM(ledger_entries.amount_nano_usd) = wallets.balance_nano_usd`,
`reserved_nano_usd = SUM(active holds)`). It runs in ~20s and prints
`RESULT: all acceptance checks passed`.

Still open: it emits no artifact, so the "validates an artifact" clause of the reference
journey is unproven, and it is not yet wired into CI.

**B-02 (P2) Payment trust boundary is undocumented.** A Workspace with `billing:manage`
supplies its own `webhook_secret` in the payment-account config, so it can self-sign a
`checkout.session.completed` for its own pending order and mint credits. That is harmless
when the Workspace also brings its own upstream provider keys; it is a direct loss when
the operator funds providers centrally and sells access. Either state the boundary in
`README.md` ("a Workspace that can configure a payment account can also credit its own
wallets") or require server-side reconciliation before a self-configured channel credits
a wallet.

**B-03 (P2) Media and video responses carry no charge.** `internal/gateway/media.go`
settles through the same ledger but sets only `X-SoloAPI-Provider`. Apply
`setChargeHeaders` to those paths for parity.

**B-04 (P2) No formatter or static-analysis gate.** CI runs `go vet` only. `gofmt -l .` and
`staticcheck ./...` as separate steps would catch the format drift that already exists and
the class of bug vet misses (unused results, ineffective assignments).

**B-05 (P3) `undercollected` is not surfaced to the client.** When a charge is capped by
the available balance, the response reports the capped debit but not the shortfall. Add
`X-SoloAPI-Undercollected-Nano-USD` so an integrator can distinguish "cheap" from "we ate
the difference".

**B-06 (P3) Login has no attempt limiting.** Password recovery codes are limited to three
per 15 minutes; `/api/v1/auth/login` has no counter, so credential stuffing is bounded only
by scrypt cost. Reuse the `redisx` atomic counter already used for gateway RPM.

**B-07 (P3) Session tokens live in `localStorage`.** `web/app/composables/useSoloApi.ts`
persists the bearer token where any XSS can read it. An httpOnly cookie with CSRF
protection, or a short access token plus refresh, would remove that class.

**B-08 (P3) No private vulnerability channel.** `AGENTS.md` now carries the contributor and
handoff rules, but the repository has no `SECURITY.md` and no issue template, so a
researcher who finds a ledger or isolation bug has nowhere to report it privately. A
project that accepts unattended PRs should say how to report one.

**B-09 (P3) Compose Redis profile needs documentation.** `--profile redis` starts the
service but `soloapi-core` receives `REDIS_URL` only if the operator exports it, so the
profile alone changes nothing. `soloapi-core` also has no healthcheck.

## Suggested sequencing

1. Wire `scripts/acceptance-smoke.sh` into CI next to `go-test`, then extend it to emit
   and validate an artifact — that converts the stated first-delivery outcome into a
   regression test rather than a one-off measurement.
2. B-02 and B-03 — both touch money that a customer can see.
3. B-04 — cheap, and protects the rest.
4. B-05 through B-09 — polish once the above are closed.

## Verification for this PR

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18, against a dedicated disposable
database (`soloapi_audit_test`):

- `go vet ./...` — clean, exit 0.
- `TEST_DATABASE_URL=…/soloapi_audit_test go test -race -p 1 -count=1 ./...` — every
  package passes (`account` 16.5s, `gateway` 30.8s, `payment` 14.9s, `auth`, `analytics`,
  `bootstrap`, `cmd/server`, …), no build failures.
- `SMOKE_DATABASE_URL=…/soloapi_smoke ./scripts/acceptance-smoke.sh` — 19 checks, all
  pass: `X-SoloAPI-Charge-Nano-USD: 1500000` for 1000 in + 500 out at \$1/M; wallet
  `98 500 000` after one buffered call and `95 500 000` after the task settled
  `3 000 000`; the sub-call four seconds past a 2s TTL still returned `200`;
  `X-SoloAPI-Workspace-Slug: acme` ignored under `ENV=prod`; foreign `app_id` registration
  `400` while the default App registration `201`; ledger and hold invariants hold.
- CI (`go-test`, `web-build`, `browser-e2e`) green on the parent commit.
- Rollback: revert the merge commit; no migration is involved and no data changes shape.
