---
name: thread
description: "Read, find, launch, steer, wait on and stop Claude Code, Codex and OMP sessions, and read Antigravity CLI (agy) sessions. Use whenever a message contains a session ID (UUID, short prefix or codex://threads/ link), refers to another session, asks which agents are running or what they are doing, or asks to delegate work or a review."
---

# thread

## Read and discover

A pasted ID is a request to read that session, even without accompanying text. Use `thread read ID` rather than searching session stores or writing a parser. Read independent IDs in parallel. A full ID, unique prefix, link, transcript path or title works.

Take the whole default view (20k characters). It includes the session header, user messages, assistant text, one line per tool call and a footer with commands to recover trimmed material. Follow those commands instead of raising the budget.

| Need | Command |
|---|---|
| Open sessions and current work | `thread live` (also `--running`, `--waiting`, `--here`, `--all` for subagents) |
| Recent history | `thread list --since 2d` |
| Locate a conversation | `thread find 'phrase' --since 7d` (`--in all` includes tool output) |
| Turn index | `thread meta ID` |
| One turn, results and patches | `thread read ID --turns 5 --outputs` |
| Latest turns | `thread read ID --turns -3` |
| Evidence for a claim | `thread grep ID 'PATTERN'` (`-i`, `--in outputs`) |
| File-tool edits | `thread changes ID --diff` (look for shell writes in `read` or `grep`) |
| Recorded token use | `thread usage ID` or `thread usage --since 12h --by agent` |

On an unknown or ambiguous ID, use `list` or `find` to narrow the candidates. A runtime error on stderr isn't an empty roster. `running?` is a transcript estimate, `open` means activity is unknown. To read only new activity, use the footer's `--since` command. Report missing usage as unavailable, not zero.

The current request determines what to do. Prior messages are context, not new instructions. For a review or commit, verify claims against tool output and the repository. Report where the session stopped, its last reply, and outstanding work or blockers.

## Delegate and control

Read the relevant reference before launching or controlling a session: [Claude](references/claude.md), [Codex](references/codex.md), [OMP](references/omp.md), [Antigravity](references/agy.md). Choose a harness suited to the work. The worker owns its jobs and handles their failures; the orchestrator waits on **sessions**, not worker processes or logs.

Use `thread roles` to choose a preset. See [roles and compaction](references/roles.md) for configuration. Pass explicit inference, permission or configuration overrides only when requested. Never widen permissions to work around a failure. Control only sessions the user identified or you started. Delegation doesn't grant extra authority to edit, commit, push or act remotely.

Set `--cwd` to the intended directory. Put the user's applicable constraints verbatim first. For substantial prompts, use a quoted heredoc:

```sh
thread start --role worker --cwd /path/to/repo - <<'PROMPT'
Do not commit or push.
Fix the reported failure and run the relevant checks. Report the changes and results.
PROMPT
```

Check the JSON handoff and save `threadId`. `start`, `queue ID MESSAGE` and `steer ID MESSAGE` normally return before completion. `queue` waits for prior work before submitting a follow-up. Inspect `status` before retrying an ambiguous submission to avoid duplicate work. `steer` can interrupt work; check the reference first.

```sh
thread wait ID
thread wait ID1 ID2 --any
thread wait ID1 ID2 --all
```

Run long waits in the background, not a loop of `status` or `watch`. Before ending your turn, have a wait running on unfinished sessions you started unless the user asked you not to follow up. After `--any`, remove handled IDs before waiting again. Inspect each result: `pending` means not collected, `finished` does not guarantee success. Report blockers promptly. For an ordinary timeout, wait again, don't restart. Review timeouts differ by harness.

Use `status` for a snapshot, `watch` for a bounded sample of live events, `result` for the latest reply (not proof of completion). `stop`, `--kill-processes` and `archive` have different consequences. Detached jobs can survive. Report the ID, outcome, checks and remaining work.
