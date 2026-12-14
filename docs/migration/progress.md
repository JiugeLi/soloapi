# SoloAPI Migration & Feature Parity Progress

- **Target Repository (`JiugeLi/soloapi`)**: `ea654653f45830bb3fad08db5aebece714ba1fc5` (`origin/main`)
- **Reference Repository (`JiugeLi/soloapi-cloud`)**: `9401f1c088be967f2f316679ca32630b2abec46a` (read-only)
- **Feature Branch**: `feat/soloapi-feature-parity` (worktree `/home/jiuge/JiugeCode/SoloApi/soloapi-parity`)

## Baseline Verification (`ea654653f45830bb3fad08db5aebece714ba1fc5`)
- **Go**: `go version go1.24.4 linux/amd64`
- **`go vet ./...`**: passed (exit 0)
- **`TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`**:
  - `cmd/cli`: pass (`1.022s`)
  - `cmd/server`: pass (`2.188s`)
  - `internal/account`: pass (`4.616s`)
  - `internal/billing`: pass (`2.126s`)
  - `internal/deploy`: pass (`2.974s`)
  - `internal/gateway`: pass (`10.515s`)
  - `internal/gateway/protocol`: pass (`1.023s`)
  - `internal/payment`: pass (`2.926s`)
  - Pre-existing packages without test files: `internal/analytics`, `internal/auth`, `internal/capability`, `internal/config`, `internal/crypto`, `internal/db`, `internal/httpx`, `migrations`
- **Web (`v22.23.5`)**:
  - `npm ci`: passed (677 packages)
  - `npm run typecheck`: passed (`8.35s`)
  - `npm run generate`: passed (`12.6s`, 22 static routes prerendered)

## Completed IDs
- **PAY-01 (`PAY-01a..f`)** — Verified against local PostgreSQL `soloapi_test` + local Stripe/WeChat HTTP/crypto fixtures (`go vet ./...`, `go test -race -p 1 -count=1 ./...`, `cd web && npm run typecheck && npm run generate`).
- **PAY-02 (`PAY-02a..f`)** — Verified against local PostgreSQL `soloapi_test` + local Stripe/WeChat HTTP/crypto fixtures (`go vet ./...`, `go test -race -p 1 -count=1 ./...`, `cd web && npm run typecheck && npm run generate`).
- **TEN-01 (`TEN-01a..d` Verified; `TEN-01e` Implemented, verification pending)** — Workspace members, invitations, last-owner protection, ownership transfer preserving system roles, cross-workspace RBAC across all admin handlers (`internal/account/tenancy_test.go`), and per-tab `sessionStorage` + `/auth/me` membership refresh (`typecheck` & `generate` pass; Playwright two-tab check pending in `UI-01b`).

### Matrix Counts
- **Verified**: 16 (`PAY-01a..f`, `PAY-02a..f`, `TEN-01a..d`)
- **Implemented, verification pending**: 1 (`TEN-01e` — pending Playwright two-tab check in `UI-01b`)
- **Open**: 42
- **Blocked**: 0
- **Excluded with reason**: 8

## Verification Log
### Phase 2 — TEN-01
- `go vet ./...`: passed (exit 0)
- `TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" go test -race -p 1 -count=1 ./...`:
  - `cmd/cli`: pass (`1.023s`)
  - `cmd/server`: pass (`2.213s`)
  - `internal/account`: pass (`9.716s`)
  - `internal/billing`: pass (`1.906s`)
  - `internal/deploy`: pass (`2.857s`)
  - `internal/gateway`: pass (`10.035s`)
  - `internal/gateway/protocol`: pass (`1.023s`)
  - `internal/payment`: pass (`11.347s`)
- `cd web && npm run typecheck && npm run generate`: passed (`8.45s` typecheck, `7.85s` generate, 22 routes)

### Phase 1 — PAY-01 & PAY-02
- Passed cleanly in commit `4c46d11`.

## Commits
- `c3db528`: Phase 0 parity matrix and progress tracking baseline (`docs/migration/parity.md`, `docs/migration/progress.md`).
- `4c46d11`: Phase 1 (`PAY-01`, `PAY-02`) payment checkout lifecycle, verified webhooks, and lock-free refunds.
- Pending TEN-01 commit (`migrations/0006`, `internal/auth`, `internal/account`, workspace RBAC across handlers, frontend workspace switcher & members UI).

## Unresolved Issues & Sandbox Notes
- Disposable local PostgreSQL `soloapi_test` is PostgreSQL 18.7; CI runs PostgreSQL 17.
- Live Stripe / WeChat Pay / Cloudflare sandbox credentials are not configured in this local environment; Phase 1 provider flows were verified using local Stripe HTTP fixtures and real WeChat Pay v3 RSA-2048 + AEAD-AES-256-GCM cryptography, with live external sandbox confirmation remaining in the manual sandbox checklist.

## Next ID
- **DEP-01** (`DEP-01a..c`), **LED-01** (`LED-01a..d`)
