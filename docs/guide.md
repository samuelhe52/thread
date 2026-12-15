# Guide

This covers behavior and settings beyond the [README](../README.md). Run `thread COMMAND --help` for every option, and see [How control works](control.md) for differences between agents.

## Reading sessions

Commands that read a session accept a full ID, a unique prefix of at least 6 characters, a `codex://threads/` link, a transcript path, a title, or pasted text containing a full ID.

```sh
thread read ID                        # conversation and tool counts
thread read ID --tools                # list each tool call
thread read ID --turns 5 --outputs    # one turn, with tool output and diffs
thread read ID --turns -3             # last three turns
thread read ID --since 2h             # recent activity only
thread read ID --full                 # everything, unclipped
thread meta ID                        # one line per turn
```

`read` stops at 12,000 characters by default and keeps the latest prompt and reply first. Its footer says what was left out. Change the limit with `--budget N`, or remove it with `--budget 0`.

`grep` uses Go regular expressions. Add `-F` for literal text. Most reading commands accept `--agent` to search one agent's sessions and `--json` for scripts.

## Live sessions

`thread live` asks each agent what's open and never starts one. Use `--running`, `--waiting` or `--here` to narrow the list.

- `open` means the session exists but its activity is unknown.
- `running?` in `list`, `read` and `meta` is a guess from the transcript.
- Codex sessions outside its shared server don't appear.
- OMP sessions appear if they're on OMP's local mesh, run by `thread`, or using the [extension](control.md#terminal-extension). Sessions known only through the mesh can't be shown as waiting.
- Antigravity can't report that it's waiting, and its status may lag.

## Working with workers

Control commands print JSON. `finished` means the work settled, not that it succeeded, so check the result.

- `wait` has no time limit unless you pass `--seconds`. Cancelling it doesn't stop the worker.
- With several IDs, `wait` returns early if any session needs a person, even with `--all`. `pending` marks results it didn't collect.
- `start`, `queue` and `steer` read the message from stdin if you pass `-`.
- `review` covers uncommitted changes unless you pass `--base`, `--commit` or `--instructions`. If it times out, use `thread wait ID` to keep waiting.
- `release` closes an idle Claude or OMP worker and prints the command that reopens its conversation.
- `release` and `stop --kill-processes` can end processes the worker started. Jobs on other machines may keep running.

## Permissions

| Agent | Default | Restrict with |
|---|---|---|
| Claude Code | `bypassPermissions` | `--permission-mode`, `--allowed-tools`, `--disallowed-tools` |
| Codex | `danger-full-access`, never asks | `--sandbox`, `--ask-for-approval` |
| OMP | Your OMP defaults | `--approval-mode`, `--tools` |

Add `--dry-run` to `start` to see the resolved settings without launching anything.

## Launch presets

Save common settings as roles in `~/.config/thread/roles.toml`:

```toml
default_role = "worker"

[roles.worker]
agent = "omp"
effort = "high"
compact_at = 150000

[roles.worker.config]
"providers.cacheWarming" = "off"

[roles.review]
agent = "codex"
sandbox = "read-only"
```

`start` uses the default role, or the one you name with `--role`. `review` uses the `review` role if it matches the chosen agent. Flags override role values, and `thread roles` lists what's configured.

`compact_at` sets when the agent compacts its context. It isn't a hard limit. Claude accepts 100k to 1M.

Don't put secrets in roles or command lines, because agents may save them.

## Token usage

`thread usage` adds up the counts recorded in transcripts. They aren't billing data.

- Input includes cached tokens. Output includes reasoning where the agent reports it.
- A missing count is unknown, not zero.
- Naming a session doesn't include its subagents. With no IDs, `usage` scans every session, including subagents stored separately.

## Agent skill

The [skill](../skills/thread/SKILL.md) teaches agents when and how to use `thread`. Manage it with the [`skills` CLI](https://github.com/vercel-labs/skills):

```sh
npx skills add samuelhe52/thread -g    # install for your account
npx skills update thread -g
npx skills remove thread -g
```

OMP isn't in that tool's agent list, but it reads the shared `~/.agents/skills` directory. Choose Codex or another agent marked as universal to install there.

To install by hand, copy the whole `skills/thread` directory, including `references`:

| Agent | Copy to |
|---|---|
| Claude Code | `~/.claude/skills/thread` |
| Codex, OMP | `~/.agents/skills/thread` |
| Antigravity CLI | `~/.gemini/config/skills/thread` |

Restart your agents after installing or updating. Update the CLI and skill together, because the skill may describe commands an older `thread` doesn't have.

If you're working on `thread` itself, link those paths to `skills/thread` in your checkout instead of copying, so your edits take effect without reinstalling.

## Where sessions are read from

| Agent | Location | Override |
|---|---|---|
| Claude Code | `~/.claude/projects` | `CLAUDE_CONFIG_DIR` |
| Codex | `~/.codex/sessions`, `~/.codex/archived_sessions` | `CODEX_HOME` |
| OMP | `~/.omp/agent/sessions` | `THREAD_OMP_DIR`, then `PI_CODING_AGENT_DIR` |
| Antigravity CLI | `~/.gemini/antigravity-cli/brain` | |

Antigravity conversations without a local transcript can't be read or searched.

`thread` itself installs to `~/.local/bin`. Set `THREAD_BIN_DIR` when running `./install.sh` to change that. Roles follow `XDG_CONFIG_HOME`.
