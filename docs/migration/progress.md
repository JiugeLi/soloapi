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
- None yet (Phase 0 baseline & parity audit complete).

## Commits
- Pending Phase 0 commit (`docs/migration/parity.md`, `docs/migration/progress.md`).

## Unresolved Issues & Sandbox Notes
- Disposable local PostgreSQL `soloapi_test` is PostgreSQL 18.7; CI runs PostgreSQL 17.
- Live Stripe / WeChat Pay / Cloudflare sandbox credentials are not configured in this local environment; automated tests will verify provider contracts with local cryptographic/HTTP fixtures and record live sandbox confirmation as pending external verification.

## Next ID
- **PAY-01** (`PAY-01a..f`) and **PAY-02** (`PAY-02a..f`)
