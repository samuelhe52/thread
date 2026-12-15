# 007 — Release workers instead of archiving: Plan

| | |
| --- | --- |
| **Status** | Implemented ([action](001-action.md)) |
| **Anchor date** | 2026-12-16 |
| **Related** | [Unified control](../003-unified-control/000-plan.md), [OMP session control](../004-omp-session-control/000-plan.md) |

## Background

`thread archive` had a different meaning in each harness. Claude removed a background session, Codex filed the thread and its subagents away, and OMP shut down a worker without archiving anything. An orchestrator shouldn't file away a user's Codex threads. Taking over an OMP conversation in a terminal does require ending `thread`'s worker, but nothing called `archive` suggested that, and it aborted active work without warning.

## Design

`thread release ID` ends a background worker, keeps its conversation and returns the command that reopens it.

| Session | Behavior |
| --- | --- |
| Managed OMP worker | Shut it down. The returned `omp --resume` command includes the worker's profile, because profiles have separate session stores. |
| Claude background session | Run `claude rm`. Say that Claude may delete the session's worktree. |
| Codex | Fail. A shared server hosts the thread, so `thread` has no worker to release. |
| Foreground OMP terminal | Fail. The user already owns it. |

Release refuses while a session is working, blocked or waiting on background jobs. The caller must `wait` or `stop` first. If `claude rm` refuses to discard work, pass the refusal on and never add its override flags.

Remove `archive` without an alias. The maintainer doesn't want backward compatibility. Users can still run `codex archive` themselves.

**Codex hard stop.** `stop --kill-processes` archives and immediately unarchives the thread, only because archiving shuts it down. Replace that with `thread/backgroundTerminals/clean`, which ends the thread's tracked commands directly. The call is experimental, so test it against a real server first. If it isn't reliable, make the flag unsupported for Codex instead of keeping the archive step.

## Alternatives & decisions

| Choice | Reason |
| --- | --- |
| Share one verb between OMP and Claude. | Both end a background worker and keep a resumable conversation. Worktree deletion is the main difference, so the result mentions it. |
| Don't keep `archive` for Claude and Codex. | Claude's cleanup is useful to an orchestrator. Codex's is filing that belongs to the user. |
| Don't treat release on Codex as a successful no-op. | [003](../003-unified-control/000-plan.md) requires unsupported operations to fail explicitly. |
| Stop archiving during a Codex hard stop. | In Codex 0.177.4 source (inspected 2026-12-16), archive also shuts down and files every descendant thread. Unarchive restores descendants, including ones archived earlier. A failed unarchive leaves the thread unresumable until the user restores it. |

## Validation and acceptance criteria

- An OMP conversation started under a named profile can be released and reopened with the returned command.
- Release during active work fails and leaves the work running. A concurrent `queue` can't be lost to a release.
- After a Codex hard stop, a long-running tracked command is gone, the thread was never archived, and it accepts another turn.
