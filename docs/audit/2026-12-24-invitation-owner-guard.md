# SoloAPI health check — 2026-12-24 (invitation owner-role guard)

Baseline: `main` at `109807d` (PRs #12–#17 remain open; this pass uses a separate branch
from `main` and touches only `internal/account/members.go`, a new account test file, and
documentation).

## Verdict

Direct member management enforces two owner-role guards: an admin without owner-transfer
authority cannot change an owner's role (`403 forbidden`), and the last workspace owner
cannot be demoted or removed (`409 last_owner_protected`). Accepting a pending workspace
invitation bypassed both guards: `handleAcceptInvitation` upserted `workspace_members`
with the invitation's role and permissions without checking the existing membership or
the remaining owners. A workspace admin could create a `member`-role invitation for the
sole owner's email, and once the owner accepted it the workspace was left with zero
owners (`role='member'`); the direct endpoint rejects the same transition.

## Reproduced before the fix

Added `internal/account/invitation_owner_test.go` only on `main@109807d` and ran against a
fresh disposable PostgreSQL 18.7 database (`soloapi_invite_1224`):

- Sole workspace owner accepting an admin-created `member` invitation returned
  `200 {"invitation":{...},"ok":true}` with `role: "member"` and `owners = 0`, instead of
  `409 last_owner_protected`.
- With a second owner present, an admin-created invitation demoting an existing owner
  also succeeded instead of `403 forbidden`.

## Fixed

**`internal/account/members.go`**

- `handleAcceptInvitation` now locks the workspace's membership rows inside the existing
  transaction and inspects the accepting user's current membership and the remaining
  owner count. When the user is already a member and the transition involves the `owner`
  role, it returns `409 last_owner_protected` for demoting the last owner and
  `403 forbidden` unless the invitation creator (`invited_by`) still holds owner-transfer
  authority (`canGrantOwnerRoleTx`: system owner, or a workspace member whose role allows
  `members:transfer_owner`).
- Upserts for non-owner role changes and invitations to new members are unchanged.

**`internal/account/invitation_owner_test.go`**

- Failing test plus positive controls: valid admin and owner invitations to new users
  still succeed.

**Docs.** `README.md` and `README.zh-CN.md` state that invitation acceptance cannot
bypass the owner-role protections.

## Compatibility and rollback

- No schema change, new migration, or response shape change. Existing valid invitations
  continue to work.
- Reverting this commit restores the previous bypass: invitations can demote existing
  owners and the last workspace owner.

## Verification

Executed on Ubuntu 26.04, Go 1.24.4, PostgreSQL 18.7, disposable databases only:

- Baseline `109807d` + test only: new test fails as described above.
- After fix: targeted `go test -run
  "TestInvitationAcceptanceCannotBypassOwnerGuards|TestWorkspaceMembersInvitationsOwnershipAndTenantIsolation"`
  passes; `gofmt -l .` empty, `go vet ./...` and `staticcheck ./...` clean;
  `go test -race -p 1 -count=1 ./...` passes on fresh database `soloapi_full_invite_1224`.
- `scripts/acceptance-smoke.sh` passes on separate fresh database
  `soloapi_smoke_invite_1224`.
- Not run: browser E2E and web build (no frontend changes); live deployment.

## Next highest-value gaps

1. The open PRs listed in the previous audit (#12–#17) still own login throttling,
   workspace selection, disabled-App access, video charge headers, reference-journey
   order funding, refund validation, and deployment recovery.
2. Second-App update isolation assertion in `examples/reference-journeys` remains with
   PR #14.
3. No test covers concurrent invitation acceptance racing with a direct member role
   change; the new `FOR UPDATE` lock mirrors `handleUpdateMemberRole`, so both paths now
   serialize on the workspace's membership rows.
