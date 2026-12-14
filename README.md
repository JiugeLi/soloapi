# SoloAPI

Open-source, self-hostable AI infrastructure platform built with **Go**, **PostgreSQL**, and **Nuxt UI**.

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

### 1. Start Go Core Server

```bash
cp .env.example .env
go test -race -p 1 ./...
go run ./cmd/server
```

### 2. Start Nuxt UI Console & SoloMux Portal

```bash
cd web
npm install
npm run dev
```

Visit `http://127.0.0.1:3000/setup` to create your Owner account and default SoloMux Workspace.

### 3. Use the Go CLI

```bash
go build -o soloapi ./cmd/cli
./soloapi doctor
SOLOAPI_API_KEY=sk-solo-... ./soloapi models
SOLOAPI_API_KEY=sk-solo-... ./soloapi chat --model solo-auto --stream "Hello SoloAPI"
```

## Quick Start (Docker Compose)

```bash
export MASTER_ENCRYPTION_KEY=$(openssl rand -hex 32)
docker compose -f deploy/docker-compose.yml up -d --build
```

## Request settlement

Token-priced requests settle using usage reported by the upstream provider. If a request exceeds its hold, SoloAPI can use the wallet's unreserved balance for the difference. The request log shows the amount actually debited and records any cap. A task budget is a hard limit. Successful sub-calls accrue against that budget, and completing the task posts the wallet debit.

An interrupted stream settles any token usage received before the interruption. Missing usage produces an error and releases the request reservation without a token debit. An incomplete flat-rate model stream also releases its reservation. Once stream headers have been sent, the gateway reports finalization errors in the request log and the `X-SoloAPI-Stream-Error` HTTP trailer.

## Multiple API keys for one model provider

Open **Admin → Providers** and edit the existing provider. Add a named upstream key and save. To replace a key, add its replacement and select **Remove on save** on the old key in the same edit. The model and its routes keep using the provider you already configured.

SoloAPI encrypts each key and rotates model requests across available keys. A credential rejection or upstream rate limit triggers another attempt with the same provider before the gateway tries the next provider route. Rate-limited keys cool down according to the upstream `Retry-After` header when present. Key failover happens before the client receives a response, and the successful request is billed once.

The provider API accepts `credentials` on create and `add_credentials` plus `remove_credential_ids` on update. Each new credential has a `name` and an `api_key`. Responses return only active credential names and IDs. Existing single-key configurations work with the same provider routes.

## One public model ID across suppliers

In **Admin → Providers**, import each supplier's model into the same model pool. Each route can specify the supplier's own upstream model ID. Clients keep sending the pool's public model ID as `model`. Choose the pool's routing policy in **Admin → Router**, where you can prioritize a supplier, use the lowest configured procurement cost, prefer low measured latency, or distribute traffic by weight.

SoloAPI skips routes whose keys are cooling down. If a supplier explicitly rejects the configured model for one key, the gateway tries another eligible key on that route and then moves on to the next supplier. The model rejection temporarily affects only that key and route. Supplier and key retries happen before the response starts.

## Daily API-key limits and hold recovery

A daily API-key limit counts both in-flight reservations and actual debits on the UTC day the funds were reserved. Requests that cannot reserve funds within the limit return HTTP 402 with `daily_limit_exceeded`. If reported usage exceeds its reservation, the debit stays within the key's remaining limit and preserves other active reservations. A task reserves its full budget against the key that created it. A limited key must use tasks created with that key.

Per-key accounting starts with reservations created after migration `0004`. The server checks for stale holds at startup and once a minute. It settles a recorded request charge or a task's consumed budget once, and releases expired holds without recorded usage. A running gateway request renews its hold while it is in flight.
