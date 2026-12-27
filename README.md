# SoloAPI

**English** · [简体中文](README.zh-CN.md)

**Turn your Agent into a paid SaaS product. Reuse the same infrastructure for the next one.**

SoloAPI is a self-hosted, source-available SaaS foundation for AI applications and Agent harnesses. Keep your existing Agent, workflow and user interface. SoloAPI brings together a model gateway, intelligent routing, capability management, orders, billing and operational analytics so you can launch multiple products without rebuilding those systems for each one.

Your App controls orchestration. For a LangGraph workflow or a harness built around Pi, DeepSeek or OpenCode, connect at the App boundary through the gateway API or an external Agent endpoint. This approach keeps runtime-specific integration in your code. It does not assume a bundled adapter for each runtime.

Use the **SoloAPI CLI** to check connectivity, try models, manage Apps and inspect usage. Run Core on your own infrastructure with Go and PostgreSQL or Docker Compose. Map custom domains to Workspaces and optionally publish Apps to Cloudflare Workers.

[Run locally](#quick-start-local-development) · [Docker Compose](#quick-start-docker-compose) · [Verification](#full-verification-suite) · [Contributor and agent guide](AGENTS.md) · [Security](SECURITY.md)

> **Working on this repository with a coding agent?** Read [AGENTS.md](AGENTS.md) before editing. It defines the architecture, priority order, acceptance tests and handoff format. If your tool does not load repository instructions automatically, give it both files explicitly.

## Architecture

Each App decides how to complete a job. Apps share SoloAPI for access control, routing and accounting.

[![SoloAPI architecture showing shared access, routing, billing and operations across Apps and a multi-call task settlement](docs/architecture.svg)](docs/architecture.svg)

## How a presentation gets delivered and reconciled

In this successful example, the App validates the file. SoloAPI groups multiple model calls into one task settlement.

```mermaid
sequenceDiagram
    participant U as User
    participant A as Presentation App
    participant S as SoloAPI
    participant M as Model provider
    U->>A: Submit topic
    A->>S: Create task and reserve budget
    S-->>A: Return task ID
    loop Outline, then slide content
        A->>S: Call with the same task ID
        S->>M: Route request
        M-->>S: Content and usage
        S-->>A: Return content
    end
    A->>A: Build and validate the file
    A->>S: Complete task
    S->>S: Settle task and release unused hold
    A-->>U: Offer download
```

Use the task ID to reconcile call usage with the final debit. Separately verify that the user can download a valid file.

## What belongs where?

| You own in your App | SoloAPI provides |
| --- | --- |
| Brand, domain experience and customer journey | Workspaces, Apps, SoloMux portal, users and API keys |
| Agent framework, prompts, tools and workflow decisions | A shared gateway for models, tools, MCP and external Agents |
| What counts as a valid result and when to deliver it | Request settlement, task budget holds and usage attribution via `X-SoloAPI-Task-Id` |
| Product pricing decisions and customer support | Orders, balances, ledger entries and operational logs |

For example, a presentation App can request an outline and then generate slides. The App checks that the file opens and delivers it to the right customer. SoloAPI tracks the calls against one task budget. A second text App can use simple request billing on the same installation. Neither App should have to implement a wallet.

## Product goals and proof

These are acceptance targets for contributors. The setup below checks connectivity; `scripts/acceptance-smoke.sh` checks metered calls and ledger reconciliation with test credit and a mock provider. The [reference App](examples/reference-journeys/README.md#download-and-open-the-example) also verifies authenticated HTML deck downloads and matches the task to a single debit. Time independent onboarding trials separately.

1. **First launch in 30 minutes.** Starting before installation with a working Agent and sandbox credentials, time a new developer through setup, test entitlement, job submission, retrieval of a valid result and reconciliation. Report failures and manual interventions. Separate developer trials from scripted runs.
2. **A charge an operator can explain.** Follow a test order or entitlement through the task, individual calls, usage and final ledger effect. Replay a failure and verify that retries do not double-charge. Report missing upstream costs as unknown.
3. **Second launch without Core changes.** Configure an independent App using public interfaces. Verify that the same email in different Apps cannot access another customer's results or spending rights. No direct database edits or private example code should be needed.

For open-ended development, first protect data and balances, then remove the earliest measured obstacle to a verified delivery. Next prove reuse, improve operations and only then expand publishing and discovery. See the [acceptance scenarios](AGENTS.md#reference-journeys-and-acceptance).

## Core Architecture Principles

1. **One Core**: Single Go modular monolith (`cmd/server`).
2. **One Database**: PostgreSQL as the single authoritative business and ledger database.
3. **One Gateway**: Unified `/v1/*` gateway for Models, Tools, MCP, and external Agents (with `solo-auto` smart routing).
4. **One Ledger**: Strictly integer nano-USD (`1 USD = 1,000,000,000` units) ACID accounting supporting Request-level and Task-level billing.
5. **Cloud Agnostic**: Deploy anywhere via Docker Compose or single binary; Cloudflare Workers publishing is an optional App deployment target (`internal/deploy`), never a runtime dependency of SoloAPI Core.
6. **Unified User & Portal Model**:
   - Every Workspace comes with a built-in **SoloMux** default App (its user portal for AI gateway usage, orders, balances, and API keys) and supports additional custom Apps.
   - The default Workspace (`is_default = true`) serves SoloMux on the main domain; additional Workspaces map via `custom_domain`.
   - Unified `users` table serves both SoloMux users and App end-users, with granular `owner` / `admin` RBAC permissions.

## Quick Start (Local Development)

Use Go 1.24 or later, a running PostgreSQL instance, Node.js 22, npm and OpenSSL. Run commands from the repository root in a POSIX shell. The default development URL expects a local database and role both named `soloapi` with password `soloapi`. Create them first or supply your own development URL. The server applies migrations at startup.

### 1. Start Go Core Server

On first setup, generate a persistent development key. Keep the file private. For an existing installation, retain its original key. Review the file before sourcing it and use shell-safe quoting for custom values.

```bash
if [ ! -e .env ]; then
  (umask 077 && key=$(openssl rand -hex 32) &&
    sed "s/^MASTER_ENCRYPTION_KEY=.*/MASTER_ENCRYPTION_KEY=$key/" .env.example > .env)
fi
# Edit DATABASE_URL in .env if needed, then export the settings.
set -a
. ./.env
set +a
go run ./cmd/server
```

### 2. Start Nuxt UI Console & SoloMux Portal

Open a second terminal at the repository root.

```bash
cd web
npm ci
npm run dev
```

Visit `http://127.0.0.1:3000/setup` to create your Owner account and default SoloMux Workspace.

### 3. Check connectivity with the Go CLI

Leave both servers running. In a third terminal, run the following from the repository root. The CLI defaults to `http://127.0.0.1:8080`. Check health and setup status before adding credentials.

```bash
go build -o soloapi ./cmd/cli
./soloapi doctor
```

For authenticated calls, configure a provider and model route, grant access to the App, provision test credit as needed and set `SOLOAPI_API_KEY` privately in your shell. Use a test provider. Live calls can incur charges. The media examples require matching upstream capabilities.

```bash
./soloapi models
./soloapi chat --model solo-auto --stream "Hello SoloAPI"
./soloapi image generate --prompt "Isometric server rack"
./soloapi audio speech --model tts-1 --input "Hello" --output out.mp3
./soloapi video create --model sora-2 --prompt "Dawn skyline"
```

Admin & self-service CLI groups: `auth {login,me,keys}`, `product|app {list,create,rotate-token,runtime-config}`, and `ops {overview,wallet,logs,providers,capabilities,workspaces,users,orders,packages,plans,subscriptions}`.

## Quick Start (Docker Compose)

```bash
# Supply a persistent 64-character hex key from your secret store.
# Generate it once with openssl rand -hex 32 for a new installation.
: "${MASTER_ENCRYPTION_KEY:?Export the original or newly generated key first}"
docker compose -f deploy/docker-compose.yml up -d --build
```

Open `http://localhost/setup` on the default port. For the CLI, set `export SOLOAPI_URL=http://localhost` in the CLI shell. Compose publishes the web proxy on port 80 by default. Keep initial setup private and replace development credentials before exposing a deployment.

To enable optional Redis acceleration with Docker Compose, add the Redis override and its profile:

```bash
docker compose -f deploy/docker-compose.yml -f deploy/docker-compose.redis.yml --profile redis up -d --build
```

`soloapi-core` reports healthy only after `/healthz` answers, which pings PostgreSQL; `soloapi-web` waits for that before it starts. The Redis override sets `REDIS_URL=redis://redis:6379/0` on Core and waits for `redis-cli ping`, so the profile alone cannot start an unwired Redis. Omit the override and profile when pointing Core at an external Redis.

## Optional Redis & Outage Behavior

SoloAPI runs natively in single-instance mode without Redis (`REDIS_URL` unset). Setting `REDIS_URL` enables cross-instance coordination using bounded 500 ms timeouts without introducing a second ledger or stale auth state:

| Subsystem | With `REDIS_URL` Configured | During Redis Outage / Timeout | Authoritative Truth |
| --- | --- | --- | --- |
| Gateway RPM Rate Limits (`internal/gateway/ratelimit.go`) | Shared atomic Lua `INCR` + `EXPIRE` window (`soloapi:rl:v1:*`) across instances | Automatic fallback to local per-instance fixed-window limiter (no request stalls) | Optional limiter + PostgreSQL daily USD limit |
| Capability Route & Pricing Cache (`internal/capability`) | Epoch invalidation (`soloapi:cap:v1:epoch`) propagates updates across instances immediately | Falls back to 10 s local L1 TTL + PostgreSQL query | PostgreSQL `capabilities`, `capability_routes`, `app_capability_bindings` |
| Provider Cooldowns (`internal/capability`) | Cooldowns (`soloapi:cap:v1:cooldown:<id>`) and manual resets sync immediately across instances | Falls back to local map + PostgreSQL `providers.cooldown_until` | PostgreSQL `providers` |
| API Keys, Sessions, Revocation (`internal/auth`) | Always queried directly against PostgreSQL (never cached in Redis) | Unaffected; revoked or disabled keys stop working immediately | PostgreSQL `api_keys`, `sessions`, `users` |
| Wallet Balances, Holds & Daily Limits (`internal/billing`) | Always executed inside PostgreSQL ACID transactions (never cached in Redis) | Unaffected; hard `daily_limit_nano_usd` and available balance caps remain strictly enforced | PostgreSQL `wallets`, `wallet_holds`, `ledger_entries` |

## Models and capabilities

In **Admin → Providers → Add provider**, pick a provider, enter a key and choose **Save and discover**. Select a saved connection to refresh its catalog. **Linked** shows routes. Switching a route off preserves its public ID and prices.

| Connection | Discovery |
| --- | --- |
| Models | Compatible model list plus Google's native catalog. Enter a Beijing workspace ID for Alibaba Cloud's native catalog and MCP tools. |
| HTTP API | Static OpenAPI paths at the base URL or its `/openapi.json`. Configure dynamic paths and agents manually. |
| MCP | Enter the full server URL. Enable individual tools from `tools/list` and submit just the arguments. |

Discovery and presets do not confirm account access. DeepSeek OCR and text to speech are presets. Call image, video, speech, API and individual MCP tools through `POST /v1/tools/{slug}/invoke`. Send a multipart file and purpose for OCR, or the upstream JSON format for other services. Async calls return upstream job details. New tools default to zero user price. Review pricing and App permissions before granting access because providers may charge for calls.

In both consoles, **Models** handles inference and **Capabilities** groups Tools, MCP servers and Agents. In **Capabilities → Add capability**, enter the full Tool, MCP server or Agent URL and an optional Bearer key, or choose an existing provider and a path. Saving creates the first route in the same transaction.

For `POST /api/v1/capabilities`, include `"upstream":{"url":"https://example.org/custom/mcp"}` or `"upstream":{"provider_id":"<uuid>","path":"/custom/mcp"}`. Direct URLs use HTTP(S) without embedded credentials, query or fragment. Direct entry creates a reusable provider. MCP providers keep the full server URL. HTTP providers share an origin, with each Tool or Agent path on its route. Use `upstream.api_key` for the optional encrypted credential. Omit `upstream` to bind routes later.

Both catalog APIs (`/api/v1/capabilities` and `/api/v1/portal/capabilities`) accept `?kind=model` or `?kind=non_model`. Omitting the filter preserves the combined catalog.

| Public endpoint | Upstream request |
| --- | --- |
| `POST /v1/tools/{slug}/invoke` | HTTP POST by default. An admin can select GET, PUT, PATCH or DELETE. GET maps a flat JSON object of strings, numbers or booleans to query parameters. |
| `POST /v1/mcp/{slug}` | A single JSON-RPC 2.0 method over POST. Session and protocol version headers pass through. JSON and SSE responses are supported. |
| `POST /v1/agents/{slug}/invoke` | Signed POST with the App's payload. Request an event stream with `Accept: text/event-stream`. |

Set `metadata.http_method` when creating a Tool or patch `http_method` on the existing entry. GET signatures cover the encoded query string without the leading `?` in place of the body. The legacy `/v1/capabilities/{slug}/invoke` endpoint remains available. For MCP and Agent event streams, charge headers are sent as HTTP trailers.

## Request settlement

Text generation supports only `POST /v1/responses` and `POST /v1/chat/completions`. Migration 0018 disables legacy Messages providers and routes without deleting history. Configure a supported upstream before switching clients.

Model requests preserve native reasoning and attachment fields on same-protocol routes. Chat and Responses translate reasoning effort, image detail and file inputs. When a route cannot represent an input, the gateway tries a compatible route and returns HTTP 422 (`unsupported_input`) if none can carry it. Uploaded file IDs must belong to the upstream account that serves the request. Set `MODEL_REQUEST_MAX_BYTES` to adjust the JSON body limit (default 8 MiB, including Base64 encoding).

Token-priced requests settle using usage reported by the upstream provider. If a request exceeds its hold, SoloAPI can use the wallet's unreserved balance for the difference. The request log shows the amount actually debited and records any cap. A task budget is a hard limit. Successful sub-calls accrue against that budget, and completing the task posts the wallet debit.

An interrupted stream settles any token usage received before the interruption. Missing usage produces an error and releases the request reservation without a token debit. An incomplete flat-rate model stream also releases its reservation. Once stream headers have been sent, the gateway reports finalization errors in the request log and the `X-SoloAPI-Stream-Error` HTTP trailer.

For `soloapi chat --stream` and `soloapi text --stream`, check the exit status before accepting the output. A read error or an error trailer received by the CLI produces a nonzero exit status and a diagnostic on stderr, even after HTTP 200. Text already printed remains on stdout. Check the request log before retrying because some usage may already have settled.

A buffered response reports the settled debit in `X-SoloAPI-Charge-Nano-USD` (integer nano-USD), so a client can show the cost of its own request without querying the request log. When the wallet cannot cover the computed charge, the same response reports the uncovered remainder in `X-SoloAPI-Undercollected-Nano-USD`; the request log records both amounts. Buffered image, speech and transcription responses publish the same headers. Streaming responses settle after their headers are sent, so they report the charge only in the request log. Video jobs expose `charge_nano_usd` on the job object and debit it only when the job completes; the completed job's `GET /v1/videos/{id}/content` download reports that settled debit in `X-SoloAPI-Charge-Nano-USD`.

A task budget's expiry follows activity. Each sub-call that presents `X-SoloAPI-Task-Id` pushes the hold's expiry forward by 30 minutes without changing the reserved amount, so a long agent run keeps its budget while it is working. A run that stops calling releases its unused budget through hold recovery.

A paid membership invoice activates the subscription, credits its included wallet amount and creates its request-quota grant in one PostgreSQL transaction. If any step fails, none of them stays applied, so a retried webhook for the same invoice delivers the missing credit and quota once. Duplicate deliveries of a settled invoice do not credit or grant again.

## Workspace and App boundaries

`X-SoloAPI-Workspace-Slug` is a development affordance for addressing a second Workspace from `localhost` and for tests. With `ENV=prod` the server ignores the header and resolves Workspaces from Host or `custom_domain` only.

Public registration, login and password recovery accept an `app_id` selector, and reject any App that does not belong to the resolved Workspace. System owners administer the installation; workspace members act only inside Workspaces where they have a membership role or their home Workspace.

Disabling a non-default App (`PATCH /api/v1/workspaces/{workspaceId}/apps/{appId}` with `{"status":"disabled"}`) immediately rejects its gateway API keys and runtime tokens (`401`) as well as its existing portal sessions, registration, login and password recovery (`403 app_disabled`). Existing users, wallets, sessions, request logs and ledger rows are kept, so re-enabling the App restores access. The built-in SoloMux App cannot be disabled.

Payment accounts are configured per Workspace under `billing:manage`. A Workspace that can configure a payment account also supplies its own provider credentials and webhook secret, so it can sign webhook events for its own orders and credit its own wallet. Treat `billing:manage` as control of that Workspace's credit balance: grant it only to people you would trust to top up the wallet, and when the installation funds upstream providers centrally, reconcile wallet credits against the payment provider before treating them as revenue.

After session authentication, the console sends `X-SoloAPI-Admin-Workspace` with the selected slug. Unknown or inaccessible selections return 403. Each operation still requires its own permission.

Public and App Runtime password login share five attempts per Workspace, App and normalized email in a fixed 15-minute window. Success clears the counter. Further attempts return HTTP 429 until expiry.

Workspace owner roles are protected across both member updates and invitation acceptance: accepting an invitation cannot demote the last remaining owner, and granting ownership or changing an owner's role requires an invitation created by someone who still holds owner-transfer authority.

## Refunds

For a partial refund, send a positive integer `amount_minor` in the order currency’s smallest unit to `POST /api/v1/payment/orders/{orderId}/refund`. For example, `200` refunds USD 2 on a USD order. **Omitting the amount or sending zero refunds the entire remaining amount on a new request.** Negative amounts return HTTP 400. Retry with the same `Idempotency-Key` and amount. A different positive amount under that key returns HTTP 409. Check the original refund before starting another one.

If a Stripe refund response reports success with a different amount or currency, SoloAPI keeps the refund pending (HTTP 202) and leaves the wallet unchanged. Check the original refund in Stripe, then call `POST /api/v1/payment/refunds/{refundId}/reconcile` with the SoloAPI refund ID. A conflicting individual refund webhook also cannot settle the request. Investigate persistent differences before issuing any new refund.

## Multiple API keys for one model provider

Open **Admin → Providers** and edit the existing provider. Add a named upstream key and save. To replace a key, add its replacement and select **Remove on save** on the old key in the same edit. The model and its routes keep using the provider you already configured.

SoloAPI encrypts each key and rotates model requests across available keys. A credential rejection or upstream rate limit triggers another attempt with the same provider before the gateway tries the next provider route. Rate-limited keys cool down according to the upstream `Retry-After` header when present. Key failover happens before the client receives a response, and the successful request is billed once.

The provider API accepts `credentials` on create and `add_credentials` plus `remove_credential_ids` on update. Each new credential has a `name` and an `api_key`. Responses return only active credential names and IDs. Existing single-key configurations work with the same provider routes.

## One public model ID across suppliers

In **Admin → Providers**, import each supplier's model into the same model pool. Each route can specify the supplier's own upstream model ID. Clients keep sending the pool's public model ID as `model`. Choose the pool's routing policy in **Admin → Router**, where you can prioritize a supplier, use the lowest configured procurement cost, prefer low measured latency, or distribute traffic by weight.

SoloAPI skips routes whose keys are cooling down. If a supplier explicitly rejects the configured model for one key, the gateway tries another eligible key on that route and then moves on to the next supplier. The model rejection temporarily affects only that key and route. Supplier and key retries happen before the response starts.

## Daily API-key limits, Upgrades & Recovery Runbooks

A daily API-key limit counts both in-flight reservations and actual debits on the UTC day the funds were reserved. Requests that cannot reserve funds within the limit return HTTP 402 with `daily_limit_exceeded`. If reported usage exceeds its reservation, the debit stays within the key's remaining limit and preserves other active reservations. A task reserves its full budget against the key that created it. A limited key must use tasks created with that key.

### Additive Schema Upgrades

Migrations `migrations/0001_init.sql` through `0017_deployment_runtime_tokens.sql` are strictly additive and idempotent, executed automatically at `cmd/server` startup via `db.Migrate`. Take a PostgreSQL backup (`deploy/backup.sh`) before upgrading production deployments.

### Background Recovery & Analytics Reconciliation

1. **Stale Hold Recovery (`internal/billing`)**: Runs at server startup and every minute to settle recorded request/task charges or release expired holds and quota reservations.
2. **Async Video & Checkout Expiry (`internal/gateway`, `internal/payment`)**: Reconciles in-flight `/v1/videos` jobs across restarts and expires stale `pending` checkout orders automatically.
3. **Request Log Outbox & Capture Retention (`internal/analytics`)**: Queue saturation writes synchronously to `request_logs` or falls back to `request_log_outbox`, drained automatically every 2 seconds and on clean shutdown. Opt-in redacted session captures (`session_capture_enabled = false` by default) expire automatically and are purged periodically.
4. **Idempotent Hourly Rollup Rebuild**: Trigger manually or via cron using `POST /api/v1/analytics/rollups/rebuild` (optionally scoped by `workspace_id`, `from`, `to`) to recompute `usage_hourly_rollups` from `request_logs` and reconcile totals against `ledger_entries`.
5. **Unknown Upstream Cost (`cost_known`)**: When a billed request had no procurement price configured, `request_logs.cost_known` (and `video_jobs.cost_known`) is `false`, so its recorded zero cost means "unknown" rather than free. `GET /api/v1/request-logs` summary and `/api/v1/analytics/overview` expose `unknown_cost_requests` and `cost_complete`; hourly rollups count them per bucket (`unknown_cost_requests`), and the Admin console labels those costs and profits as unknown instead of showing a 100% margin.
6. **Deployment Runtime Tokens (`internal/deploy`)**: Each Cloudflare Workers deployment stores the hash of the `SOLOAPI_RUNTIME_TOKEN` bound into its uploaded version (`app_deployments.runtime_token_hash`). The App's accepted token switches only after the new version is verified active, so an in-flight, failed or conflicting deployment leaves the live App usable; a verified rollback restores the token of the re-activated version. Activation happens before verification: if the verification read fails, Core retries it and, if it still fails, re-activates the previously live version so the remote Worker keeps matching the accepted token, then fails the deployment or rollback with a retry instruction. Once the in-flight row is created, the deployment or rollback runs on a bounded context detached from the client request, so a disconnect during activation still finishes and records its final state instead of leaving the row blocking later attempts. Deployments created before migration `0017` have no stored hash and keep the current token on rollback; redeploy to rotate. A deployment or rollback row left in `running` or `rolling_back` by a process crash or a failed terminal write is reclaimed once its last update is older than the bounded operation window (5 minutes plus a 1-minute margin): at server startup and before the next deploy or rollback for that App, a stale `running` row becomes `failed` and a stale `rolling_back` row returns to `rolled_back`, both with an updated error message telling the operator to retry. Rows updated within that window are never touched, so a concurrent operation still fails with `409 deployment_in_progress`. When the interrupted operation had already recorded a Worker version, reclamation first reads the remote active version: if Cloudflare already serves that version, Core re-activates the previously recorded active version so the remote Worker keeps matching the accepted runtime token, and the row records the restore (or, if there is no previous active version or the restore fails, that the remote version is unverified). If Cloudflare serves another version or the check fails, only the local row is finalized.

## Full Verification Suite

**The smoke test drops the entire public schema.** Use a dedicated disposable database named `soloapi_smoke`. For another disposable database, set `SMOKE_EXPECTED_DATABASE` to its exact name in addition to `SMOKE_DATABASE_URL`. The script checks the connected database name before dropping anything. Verify the host separately. A reset failure or a failed check returns a nonzero exit status.

**Use a disposable database only.** The [browser test](scripts/test-browser-e2e.mjs) truncates tables with cascading effects. Create a separate empty `soloapi_test` database for the example below (or run `bash scripts/setup-env.sh` on Ubuntu/Debian). Install `psql` and Chrome or Chromium. Set `PLAYWRIGHT_CHROME_PATH` if needed. Check that integration tests ran and report skips. Browser checks cover setup, navigation and selected isolation behavior. The smoke test below checks settlement using synthetic credit. See [examples/reference-journeys](examples/reference-journeys/README.md) for the offline deterministic multi-call task + second-App acceptance journey.

```bash
go version
gofmt -l .
go vet ./...
go install honnef.co/go/tools/cmd/staticcheck@2025.1.1
$(go env GOPATH)/bin/staticcheck ./...
TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...
SMOKE_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_smoke?sslmode=disable" ./scripts/acceptance-smoke.sh
cd web
npm ci
npm run typecheck
npm run generate
TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" npm run test:e2e
```

`scripts/acceptance-smoke.sh` resets the `public` schema of `SMOKE_DATABASE_URL`, starts a
mock upstream, and walks the first-delivery journey: setup, provider, model pricing, route,
gateway key, credit, one buffered call, then a task with a 2-second TTL and two sub-calls.
It fails unless the settled debit appears in `X-SoloAPI-Charge-Nano-USD`, each step debits
the wallet exactly once, the second sub-call succeeds after the original TTL has passed,
`ENV=prod` ignores `X-SoloAPI-Workspace-Slug`, a foreign `app_id` is rejected at
registration, and the wallet still equals the ledger sum with `reserved` matching its
active holds. It needs `go`, `psql`, `python3`, `curl` and `openssl`, takes about 20
seconds, prints `RESULT: all acceptance checks passed` on success, and runs as the CI
`smoke` job.

## License

[MITNC-1.0](LICENSE) (`LicenseRef-MITNC-1.0`) applies to this version, subject to the exclusions in Section 2. Earlier Apache-licensed versions and contributions retain their [Apache 2.0 terms](LICENSES/Apache-2.0.txt). Third-party dependencies retain their own licenses.
