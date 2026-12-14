# SoloAPI health check — 2026-12-14

Audit of `main` at `17bd8cf`, the docs refresh that connects the product goals in
`AGENTS.md` to setup and verification. Static review plus targeted greps; the changes in
this PR were validated by reading every touched call path. `go build`, `go vet` and
`go test` could not run in the review environment (no Go toolchain, metered network), so
CI is the compile and test gate for this branch.

## Verdict

The platform layer is in good shape. Ledger invariants, hold recovery, quota accounting,
multi-key failover, pinned pricing, tiered `solo-auto` routing, tenant RBAC and analytics
rollups are implemented and covered by tests. The gaps that remain are at the edges: the
unauthenticated entry points, one settlement lifecycle, and the absence of an executable
proof of the reference journey.

| AGENTS.md outcome | Status | Evidence |
| --- | --- | --- |
| First delivery from a clean checkout | Partial | Quick start, CLI `doctor`/`chat`, Docker Compose and the setup page exist. `README.md` now states plainly that setup "does not demonstrate a paid delivery", and nothing in the repository does, so goal 1 in the README cannot be measured in CI. |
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

**B-01 (P1) No executable reference journey.** `AGENTS.md` asks for a public,
deterministic document-generation example that runs two or more metered calls under one
task and validates the artifact, offline where possible. Nothing in the repo does this, so
neither the 30-minute onboarding metric nor the acceptance matrix under "Reference
journeys" can be measured or regression-tested. Suggested layout:

```
examples/task-delivery/
  README.md          # prerequisites, one command, expected output
  mock-upstream/     # deterministic SSE + usage JSON, no network
  run.sh             # setup -> key -> task -> 2 calls -> complete -> assert debit
  expected/          # artifact fixture + ledger expectations
```

Wire it as `scripts/example-smoke.sh` and run it in CI against the PostgreSQL service
already provisioned for `go-test`.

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

1. B-01 — it converts the stated first-delivery outcome into a test and unblocks every
   later regression claim.
2. B-02 and B-03 — both touch money that a customer can see.
3. B-04 — cheap, and protects the rest.
4. B-05 through B-09 — polish once the above are closed.

## Verification for this PR

- `go vet ./...` and `go test -race -p 1 ./...` (CI, PostgreSQL + Redis services).
- Manual: `curl -i` a buffered `/v1/chat/completions` call and confirm
  `X-SoloAPI-Charge-Nano-USD`; create a task, wait past its TTL while calling it, confirm
  sub-calls keep succeeding.
- Manual: with `ENV=prod`, send `X-SoloAPI-Workspace-Slug` and confirm the Workspace is
  resolved from Host instead.
- Rollback: revert the merge commit; no migration is involved and no data changes shape.
