# 007 — Release workers instead of archiving: Action Log

## Timeline

| Date | Change | Ref |
| --- | --- | --- |
| 2026-12-16 | `release` replaces `archive` | `ca0bbde` |
| 2026-12-16 | Codex hard stop no longer archives | This commit |

## Outcome & current state (as of 2026-12-16)

Both parts shipped as planned. `stop --kill-processes` remains the way to shut down an OMP worker mid-turn.

- **Claude can be unfinished without a process.** A background session can report `working` or `blocked` while no process is alive, for example between `/loop` iterations. Release refuses in that state. `stop` used to do nothing without a process, which would have left no way to release the session, so it now calls `claude stop` there too.
- **OMP release asks OMP whether the session has settled.** It holds the worker's mutation lock from that check through shutdown, so a concurrent `queue` is refused instead of lost.
- **Codex cleanup is acknowledged before it finishes.** The result reports `cleanupRequested`. It adds `trackedTerminalsEmpty` only when Codex's own list confirms it, and never claims that OS processes ended. A thread that isn't loaded tracks no commands and is left unloaded.
- **The experimental Codex API is enabled only on hard-stop connections.** If a Codex update removes the method, the command fails and says whether the turn was already interrupted.

## Evidence

OMP 19.5.1, isolated store and named profile: release was refused mid-turn, the turn finished, and the returned command reopened the conversation after release.

Claude Code 2.1.346: release was refused mid-turn and succeeded after `stop`. The state without a process was tested only with a fake CLI (`test_claude_stop_then_release_between_processes`).

Codex 0.177.4, on a disposable thread:

- After a plain `stop`, commands that were already established kept running, even through a later turn.
- All eight hard stops during a command ended it. In the three timed through the CLI, it exited within 130 ms.
- A hard stop also ended a background command left over from a finished turn.
- The thread accepted another turn each time, and its transcript was never moved.

## Open issues

- Hard stop doesn't reach commands started by Codex subagents or detached from Codex. Neither case was tested.
- Claude's worktree deletion through `release` was not exercised. The behavior comes from Claude's documentation.
