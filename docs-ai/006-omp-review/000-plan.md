# 006 — Native OMP review

| | |
| --- | --- |
| **Status** | Implemented ([action](001-action.md)) |
| **Anchor date** | 2026-12-16 |
| **Related** | [OMP session control](../004-omp-session-control/000-plan.md) |

## Background

In OMP 19.5.1 (inspected 2026-12-16), `ReviewCommand.execute` takes two paths. With `--no-ui`, a local `/review` asks one reviewer to inspect recent changes. With RPC dialogs enabled, the command resolves a chosen target, captures its diff and assigns reviewer tasks. Passing a branch as extra text on the headless path only sets a focus.

## Design

Launch a managed worker with RPC dialogs enabled for review. Check that OMP advertises the command before submitting `/review`. Answer only the target dialogs for that submission. Cancel approvals and unrelated requests as usual. Keep custom text in the editor so paths and PR references in it cannot redirect the command.

Use OMP's uncommitted and base branch choices. Resolve a requested Git revision to a full commit ID before answering the commit picker. Its menu shows only 20 recent subjects, but the RPC value goes straight to OMP's commit reader. Keep diff generation and reviewer orchestration in OMP.

## Acceptance

Exercise all four targets against an isolated OMP and a local test provider. Check empty diffs, incompatible dialogs, approval cancellation and timeout recovery. A completed review must come from the requested turn after any background work settles.
