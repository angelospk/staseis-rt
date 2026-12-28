# Agent rules

## Quality of service

Before you touch daily stats, quality measures (headways, OTP, frequency, segment speed) or how
they are shown, read [docs/QUALITY.md](docs/QUALITY.md). It holds the status per city, the agreed
design and the roadmap. Update it in the same PR.

## Task board

All work on Athens Transit (backend `athens-transit-rt`, app `athens-transit-app`, web
`athens-transit-map`) is tracked on one GitHub board:
https://github.com/users/angelospk/projects/3. Issues live in the repo they change. Use
`track` (`~/.local/bin/track` on the mini PC) or `gh` directly. Repo keys: `rt`, `app`, `web`.

### When work needs an issue or a PR

Backend (`athens-transit-rt`): every change goes through an issue and a PR; issue fixes join
the repo's batch PR below, never one PR per issue. It is the data source for the app and the
web. A merge to `main` runs CI and does not publish a
production image or restart the backend. The scheduled `promote.yml` workflow builds, smoke-tests
and promotes the current `main` digest around 03:00 Europe/Athens (outage/security hotfixes go
through manual `workflow_dispatch` with an explicit current-main SHA and a reason). Ask Harold
before a merge until the reviewed queue/auto-merge is enabled. Raise the load on OASA in small
steps only.

App and web (`athens-transit-app`, `athens-transit-map`): small fixes, UI tweaks and iterations
go straight to `main` after the tests, the typecheck and the build pass, with no issue, PR or
board item. In the web, a push to `main` deploys `staseis.gr`. Issue-driven work and changes
that need review use the repo's batch PR below, never one PR per issue. Open an issue only
when:

- the work will not be finished in this session (a bug or an idea to keep);
- a person must act (a deploy, a test on a phone, a decision);
- it depends on, or blocks, work in another repo;
- it is large enough that two agents could collide on it (several sessions).

Open a PR for issue fixes, when someone else must review it before it goes live, or for a risky
change (data migration, auth, push notifications, a release build); batch the repo's finished
issue fixes for the work block into that PR, never one PR per issue.

### Batch PRs and the Greptile budget

Use one batch PR per repo and work block. Never open one PR per issue. Tiny, unissue'd app and
web tweaks may go straight to `main`; issue-driven work uses the batch, even when the first
batch has one issue.

1. Work each issue on its own branch from fresh `origin/main`. Run its targeted checks,
   relevant E2E tests and local review, then commit with `Refs #N` or `Fixes #N`.
2. Before assembling, fetch `origin` and check open PRs and remote `batch/<YYYY-MM-DD>` branches.
   Reuse an open batch branch/PR; never create a second batch PR for the same repo and work
   block. The first push claims the batch branch. Never force-push, rebase or squash a shared
   batch branch; if a push is rejected, merge the remote branch and push again. Merge finished
   issue branches with `git merge --no-ff <issue-branch>` and resolve conflicts on the batch.
3. The batch is ready when every included issue passed its targeted checks and local review,
   conflicts are resolved, parity work is checked or linked, and the repo's full checks pass on
   the final batch tree. Do not wait for a second issue to open a ready one-issue batch.
4. Open ONE PR for the batch: the title summarizes it; the body has one line per issue
   `Fixes #N — short summary`, plus verification, review status and final batch SHA. Move
   included issues to `Review` with `track move` only when the PR is ready and checks pass.
   Run `track done` for each issue after merge and any required deployment evidence. Delete
   merged issue and batch branches.
5. Greptile runs only by reservation. Check the source branch has the manual-only
   Base configuration before opening. Check for automatic reviews first.
   For a ready, substantive batch with green checks and no review, run
   `~/.local/bin/greptile-budget reserve rt <PR-number> <full-head-SHA>`.
   Only exit 0 with a fresh `RESERVED` allows one immediate request on the same
   head. For a single retry after fixes and green checks on a new head, append
   `--retry-score <0|1|2>` using the verified initial score. Never reuse a grant.
   If denied or unavailable, use Astra and Gemini Helium instead.
   Report the SHA actually reviewed and address all findings.
6. If an issue fails before merge, fix it on the batch branch or drop its changes with a revert
   commit there and leave the issue `In progress` or `Blocked`; if it fails after merge, open a
   follow-up issue and revert only that issue in a new batch PR.
7. Outage or security hotfixes skip batching and land immediately.

For backend merges, ask Harold first; a merge to `main` does not deploy. Record the merge SHA
and the `promote.yml` result. If production promotion is part of acceptance and has not
succeeded, keep the issue `Review` or `Blocked`.

### Tracked work

1. Before you start, look for existing work: `track list`, `gh issue list` AND `gh pr list`
   in the repo (a PR is a task too; people often open a PR without an issue). Read the latest
   comments of the parent issue. Open a new issue only when neither exists, then `track add`.
   If this item is `In progress` or is already in a PR (including a batch PR), someone else has
   it: stop and say so. A different issue may join an open batch PR.
2. Claim it: `track claim <repo> <num> "<agent> in <thread link>"`. This sets `In progress`,
   assigns it and comments.
3. A new problem found during the work gets its own issue (`gh issue create` + `track add`),
   not a fix folded into the current task.
4. Commits say `Refs #N` or `Fixes #N`; the batch PR body lists one `Fixes #N` line per issue.
5. When a ready batch PR opens: `track move <repo> <num> Review` for each issue in it. After
   merge and required deployment evidence: `track done <repo> <num> "<PR, tests, review>"` for
   each issue. Blocked: `track block <repo> <num> <by-repo> <by-num>`, or `track move ...
   Blocked` plus a comment that names the person.
6. Work for a person (deploy, test on a phone, a decision) gets the `human` label and an
   assignee: `angelospk` (Harold — app, web, backend and hosting),
   `imertz` (Yiannis, contributor).
7. Scheduled jobs and new threads put the issue number in their brief.
8. Classify every new issue on the board: `track add <repo> <num> [status] [priority]
   [estimate_h]` sets Status, Priority and Estimate (Area comes from the repo). Do not leave
   open items without Priority and Estimate; mark work ready to pick as `Ready`.
9. Keep Status honest: `In progress` when claimed, `Blocked` with the dependency
   (`track block`), `Review` when a batch PR waits, `Done` with evidence (`track done`).
   Comment on the issue for scope changes, blockers, or decisions needed from a person.
10. Groom the backlog: before claiming a parity issue, verify its premise still holds on
    `origin/main`; close obsolete issues with one-line evidence instead of leaving them in
    `Backlog`. Do not create duplicate issues or PRs. Pick unowned `Ready`/`Backlog` work in
    Priority order.
11. A parity-check-only scheduled thread updates the board and issues only; it does not edit
    code.

## Deploy windows

Production image promotion runs in the 03:00-04:00 Europe/Athens window. The scheduled workflow
checks current `main`, green `ci.yml` on that exact SHA, builds once through the reusable
multi-architecture workflow, smoke-tests the digest, rechecks `main`/CI/window, then moves
`latest` to that exact digest. Missed windows (including spring DST) skip and report; at most
one scheduled promotion succeeds per Athens date. Manual `workflow_dispatch` bypasses only the
time window and requires the explicit current-main SHA and a reason. Production hosts still pull
`latest` on their timers; host-side window enforcement and branch protection/auto-merge are
separate slices. Fix an outage or a security problem immediately, whatever the time.
