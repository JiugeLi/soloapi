# Contributing

Read [AGENTS.md](AGENTS.md) first. It defines the product goals, architecture invariants,
priority order and the evidence a pull request should leave behind.

## Before opening a pull request

- Work on an isolated branch and keep the change reviewable. Do not auto-merge.
- Follow the verification commands in the [README](README.md#full-verification-suite):
  `gofmt -l .`, `go vet ./...`, `staticcheck ./...`, the Go race suite, the acceptance
  smoke script and, for UI changes, the web typecheck and browser E2E suite.
- Use disposable PostgreSQL databases only. The acceptance smoke script and browser E2E
  suite reset the `public` schema.
- Add a negative case for behaviour changes and update the affected public instructions
  (`README.md` and `README.zh-CN.md`) in the same pull request.
- Never commit secrets, real customer records or production credentials.

## Reporting security issues

Do not open a public issue for an unfixed vulnerability. Follow [SECURITY.md](SECURITY.md).
