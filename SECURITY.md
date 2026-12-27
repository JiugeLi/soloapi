# Security Policy

## Reporting a vulnerability

Report suspected vulnerabilities privately through GitHub:
open the repository's **Security** tab and choose **Report a vulnerability** (GitHub
private vulnerability reporting). Do not open a public issue, discussion or pull request
for an unfixed vulnerability.

A useful report includes the affected commit or version, the component and endpoint, the
impact you believe it has, and the smallest reproduction you can share. Redact bearer
tokens, API keys, webhook secrets and customer data. Run reproductions against a
disposable database only: `scripts/acceptance-smoke.sh` and the browser E2E suite reset
the `public` schema.

Please allow time for a fix and a coordinated disclosure before publishing details.

## Supported versions

Security fixes land on the `main` branch. Self-hosted deployments should track `main` or
a fork that merges it regularly. Older snapshots do not receive separate backports.

## Trust boundaries

These behaviours are deliberate parts of the design rather than vulnerabilities:

- **Payment webhooks are configured per Workspace.** A Workspace administrator with
  `billing:manage` supplies the payment provider credentials and webhook secret for that
  Workspace. That Workspace can therefore sign webhook events for its own orders and
  credit its own wallet. Treat `billing:manage` as control of the Workspace's credit
  balance. If an installation funds upstream model providers centrally, reconcile wallet
  credits against the payment provider before treating them as revenue.
- **Workspace and App isolation is enforced by Core.** Public registration, login and
  password recovery reject an `app_id` that does not belong to the resolved Workspace,
  and `X-SoloAPI-Workspace-Slug` is ignored when `ENV=prod`. A deployment that runs with
  another environment value is a development setup.
- **Owners and delegated administrators act inside their Workspace.** System owners and
  members holding `system_role = 'admin'` with explicit `system_permissions` can manage
  Workspace data by design. Report missing permission checks, not granted access.
- **The self-hosted operator controls the database.** Direct database access, the
  encryption key and the server process are outside the threat model for this repository.

## Secrets and operator responsibilities

- `MASTER_ENCRYPTION_KEY` is a 64-character hex key (32 bytes) that encrypts provider API
  keys, payment account credentials and webhook secrets, and deployment integration
  tokens at rest. `ENV=prod` refuses to start without it. Keep it in a secret manager,
  never in Git, and back it up: losing it makes stored encrypted credentials unreadable.
  If it is exposed, replace the stored upstream provider keys, payment webhook secrets
  and deployment tokens.
- `.env.example` intentionally leaves `MASTER_ENCRYPTION_KEY` empty. Generate a fresh key
  per installation with `openssl rand -hex 32`.
- Gateway API keys and session tokens are bearer credentials. Revoke API keys and log out
  sessions that may have leaked. Report any path that exposes another Workspace's keys or
  credentials. The web console keeps the session in an `HttpOnly`, `SameSite=Lax` cookie
  and sends `X-SoloAPI-CSRF: 1` on state-changing requests; a console script no longer
  persists the token in `localStorage`.
- Ledger, hold and settlement invariants are enforced in PostgreSQL transactions. A
  report showing a wallet balance that differs from the sum of its `ledger_entries`, or a
  duplicate debit for one operation, is in scope and high priority.
