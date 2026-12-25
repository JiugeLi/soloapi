# SoloAPI iteration guide

Follow [repository rules and verification gates](../AGENTS.md).

## Product direction

**Help an independent developer turn a working Agent into a self-hosted, independently branded paid product, then launch a second product without rebuilding the business infrastructure.**

The developer owns the UX, workflow, runtime, pricing policy and definition of a valid deliverable. SoloAPI supplies reusable identity and access controls, capability routing, budget enforcement, settlement, operational visibility and publishing integrations. A developer must be able to change model providers or replace an Agent without migrating customers or rewriting billing. Keep the open-source self-hosted path usable without a hosted SoloAPI account.

### What success looks like

- **First delivery.** Starting with a working Agent, documented prerequisites and sandbox credentials, a new developer follows only public instructions from a clean checkout to a usable App. An end user obtains a test entitlement, submits a job, retrieves a valid result and can see what was charged. The operator can trace the job to the relevant order or entitlement, task, attempts, usage and ledger entries.
- **Repeatability.** Add a second, independently branded App to the same installation via public contracts and configuration. Require zero Core edits, manual SQL fixes or copied billing logic. Show that credentials, results, permissions and charges cannot cross App or Workspace boundaries, including for the same email address. Respect explicitly shared Workspace resources.
- **Operability.** An operator can explain a failed or expensive job, identify the responsible route, recover safely and determine whether the product earns money. Separate customer revenue, prepaid credit, wallet debits, upstream cost and estimates. Never count a top-up twice or present missing costs as zero.

Track the fraction of fresh onboarding attempts that reach a verified test delivery within **30 minutes**. This is a target, not a performance claim. Start before installation and stop after reconciliation. Record prerequisites, elapsed time, manual interventions, failures and sample size. Report scripted runs separately from independent developer trials. For real adoption, prefer the count of independent Apps with successful, reconciled paid deliveries in successive 30-day periods when authorized data exists. Exclude demos and sandbox events. Do not add mandatory telemetry.

### How to choose work

1. Fix credible risks of data leakage, incorrect money movement, lost work or regressions in an existing journey first.
2. Reproduce the earliest obstacle to first delivery. Close one end-to-end gap with the smallest compatible change. Prefer a working CLI/API path, actionable errors and a tested example over new settings pages.
3. Prove reuse with the second App. Let observed integration friction guide SDK, CLI and machine-readable diagnostics. Make retries safe and failures actionable for coding agents.
4. Improve operational cost visibility, reliability, upgrades and deployment portability. Add runtime integrations through documented App contracts. Keep Docker and native deployment first-class.
5. Add publishing, custom-domain and discoverability improvements when supported by observed needs. Keep SEO/GEO opt-in for public content. Never expose private App data or promise traffic.

Within a priority, prefer the issue affecting more users or blocking more journeys, then the smaller reversible fix. Defer speculative abstractions, framework catalogs, cosmetic churn and unrelated rewrites. Do not change these goals or weaken tests to make progress appear better.

### Autonomous iteration protocol

- Apply this loop when asked to improve SoloAPI autonomously. For a specific user task, stay within its scope. Read current rules, README, relevant code, migrations, recent changes, open PRs and CI. Treat prior reports as leads to verify.
- On the first pass, inventory what the public quick start actually proves. Run it in an isolated environment if available. Locate the first unverified transition from a working gateway call to an App delivery. Reuse existing tests and examples. Where live dependencies are unavailable, build a repeatable local check for that transition.
- Select one measurable outcome. Record the initial evidence and a falsifiable acceptance test. Implement the change, test the unhappy path, rerun the original reproduction and update affected public instructions. Avoid stopping at an audit when a safe fix is possible.
- Run targeted tests and, for backend changes, `go test -race -p 1 -count=1 ./...` when available. Check that database-backed tests actually ran. Use the scripts declared in `web/package.json` for affected UI and verify the user journey. Report skipped checks, environmental blockers and remaining uncertainty explicitly.
- Work in this repository only. Use an isolated branch and a reviewable PR for unattended changes. Reuse a related pending PR if appropriate. Never overwrite human edits, auto-merge, deploy to production, incur real charges or expose credentials. Avoid duplicate work if a previous run is active.
- Leave a concise handoff in the PR or run report with the baseline, change, before/after evidence, test commands, limitations, rollback and next highest-value gap. On the next run check whether it still applies. If blocked, advance an independent test or fix. If no justified change remains, report that without generating churn.
