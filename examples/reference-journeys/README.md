# Reference Journeys (Offline & Deterministic)

This example implements the acceptance journeys described in [AGENTS.md](../../AGENTS.md#reference-journeys-and-acceptance) using synthetic fixtures and a local mock upstream server (zero real charges, zero private dependencies):

1. **Journey A — SoloPPT-inspired Document App (`soloppt-demo`)**
   - Bootstraps a Workspace, Provider, and metered Model (`$1.00 / 1M` input, `$2.00 / 1M` output).
   - Creates a task budget (`POST /v1/tasks`) and executes **two metered calls** under `X-SoloAPI-Task-Id` (outline + slide deck).
   - Validates the generated slide deck in App code (rejecting empty/invalid payloads without teaching Core what a presentation looks like).
   - Renders a standalone HTML presentation with escaped slide text. The example starts a local download handler after settlement and uses SoloAPI session authentication. It checks two identical owner downloads, reopens the saved attachment, and rejects anonymous requests, a different task ID, another user in the same App and the same email in App 2.
   - Replays `POST /v1/tasks/{id}/complete` concurrently and verifies a single `$0.006` wallet debit, zero residual holds, and ledger reconciliation.

2. **Journey B — Second App (`quick-text-demo`) & Tenant Isolation**
   - Adds a second independently branded App on the same installation with zero Core changes.
   - Registers the **same email** (`alice@example.com`) in App 2 and verifies distinct user/wallet isolation and cross-App task denial.
   - Executes a single-request text call (no task) and verifies independent `$0.001` settlement.

## Download and open the example

**Use an isolated, disposable PostgreSQL database.** This test truncates workspaces with cascading effects. Check the host and database before running. Run from the repository root with Go 1.24+ and the dependencies installed.

```bash
export TEST_DATABASE_URL="postgres://soloapi:soloapi@127.0.0.1:5432/soloapi_test?sslmode=disable"
SOLOAPI_DEMO_OUTPUT="$(mktemp -d)" go test -count=1 -v -race ./examples/reference-journeys/...
```

Open the logged `slides.html` path in a browser. You should see “Problem” and “Solution” as two stacked slides. The file works offline. Each run creates a private subdirectory inside the specified output directory. Omit `SOLOAPI_DEMO_OUTPUT` to let Go clean up the file automatically.

The test logs the task ID and verifies that two successful request logs total 6,000,000 nano-USD and match exactly one negative settlement for that task's hold. The download route lives only in this example's test server. It closes at the end of the test. No hosted storage, real payment, or PowerPoint export is involved.
