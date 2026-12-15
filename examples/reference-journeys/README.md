# Reference Journeys (Offline & Deterministic)

This example implements the acceptance journeys described in [AGENTS.md](../../AGENTS.md#reference-journeys-and-acceptance) using synthetic fixtures and a local mock upstream server (zero real charges, zero private dependencies):

1. **Journey A — SoloPPT-inspired Document App (`soloppt-demo`)**
   - Bootstraps a Workspace, Provider, and metered Model (`$1.00 / 1M` input, `$2.00 / 1M` output).
   - Creates a task budget (`POST /v1/tasks`) and executes **two metered calls** under `X-SoloAPI-Task-Id` (outline + slide deck).
   - Validates the generated slide deck in App code (rejecting empty/invalid payloads without teaching Core what a presentation looks like).
   - Replays `POST /v1/tasks/{id}/complete` concurrently and verifies a single `$0.006` wallet debit, zero residual holds, and ledger reconciliation.

2. **Journey B — Second App (`quick-text-demo`) & Tenant Isolation**
   - Adds a second independently branded App on the same installation with zero Core changes.
   - Registers the **same email** (`alice@example.com`) in App 2 and verifies distinct user/wallet isolation and cross-App task denial.
   - Executes a single-request text call (no task) and verifies independent `$0.001` settlement.

## Run locally

```bash
TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable" \
  go test -v -race ./examples/reference-journeys/...
```
