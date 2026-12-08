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
