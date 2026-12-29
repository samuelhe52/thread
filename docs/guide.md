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
thread read ID --turns 5 --full       # one turn, with exact code and results
thread read ID --full                 # everything, unclipped
thread meta ID                        # one line per turn
```

`read` stops at 12,000 characters by default and keeps the latest prompt and reply first. Its footer says what was left out. Change the limit with `--budget N`, or remove it with `--budget 0`. `--outputs` still clips long calls and results without a budget; `--full` doesn't.

`grep` uses Go regular expressions. Add `-F` for literal text. Most reading commands accept `--agent` to search one agent's sessions and `--json` for scripts.

For OMP skill invocations, `read`, `grep` and `find` use the prompt you typed, including `/skill:name`, not the expanded skill instructions.

`read` shows when each turn started and ended and how long it took. JSON output from `read` and `meta` has `end_ts` and `duration_ms` for each turn. They are null while a turn is running or when no reliable end time was recorded. Antigravity end times come from its conversation database, so they are also null if that is missing.

## Live sessions

`thread live` asks each agent what's open and never starts one. Use `--running`, `--waiting` or `--here` to narrow the list.

`thread live` and `thread list --running` silently skip missing or refused Codex and OMP daemon sockets and a missing `agy` CLI. OMP workers and connected terminals can still appear without the mesh. Use `--agent NAME` on either command to see why a source is unavailable.

A failed handshake, a missing token for an existing OMP socket or an unrecognized response still produces a warning on stderr. The command can succeed with partial results, including with `--json`.

- `open` means the session exists but its activity is unknown.
- `running?` in `list`, `read` and `meta` is a guess from the transcript.
- Codex sessions outside its shared server don't appear.
- OMP sessions appear if they're on OMP's local mesh, run by `thread`, or using the [extension](control.md#terminal-extension). Sessions known only through the mesh can't be shown as waiting.
- Antigravity can't report that it's waiting, and its status may lag.

## Working with workers

When a name or prefix matches no worker, the error omits missing CLIs and inactive daemons unless you select the agent with `--agent`. Once a session is identified, failures to reach its controller are reported.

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

Roles are named presets in `~/.config/thread/roles.toml`. Start from [roles.example.toml](../roles.example.toml), which has Codex and Claude roles for implementation, review, debate and quick checks, and an OMP role for long-running jobs:

```sh
mkdir -p ~/.config/thread
cp roles.example.toml ~/.config/thread/roles.toml
```

Edit the models to ones you have access to. Roles for different agents can share the file:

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

Don't put secrets in roles or command lines, because agents may save them.

### Role settings

`default_role` is the only top-level setting. Each `[roles.NAME]` table must set `agent`; everything else is optional. Keys match the `start` and `review` flags, with underscores instead of hyphens.

| Key | Agents | Value |
|---|---|---|
| `agent` | | `claude`, `codex` or `omp` |
| `description` | All | Text shown by `thread roles` |
| `model` | All | Model ID from `thread models --agent AGENT` |
| `effort` | All | Reasoning effort; `thread models` lists the levels |
| `tier` | All | `default`, or `priority` for Fast mode |
| `compact_at` | All | Context size that triggers compaction, such as `150000` or `"150k"`. Not a hard limit. Claude accepts 100k to 1M |
| `append_system_prompt` | All | Extra system instructions |
| `add_dir` | All | List of extra directories. Relative paths start from the working directory, and `~` isn't expanded. Codex rejects it with a `read-only` sandbox |
| `config` | All | Table of the agent's own settings, as you'd write them in its config file |
| `env` | All | Table of environment variables; values must be strings. Codex applies them only to the commands it runs |
| `profile` | Codex, OMP | Configuration profile name. For Codex, `NAME` loads `~/.codex/NAME.config.toml` |
| `tools` | Claude, OMP | List of tools to make available. For OMP, `["none"]` turns them all off |
| `permission_mode` | Claude | `bypassPermissions` (default), `acceptEdits`, `auto`, `manual`, `dontAsk` or `plan` |
| `allowed_tools`, `disallowed_tools` | Claude | Lists of tool permission rules |
| `definition` | Claude | Name of a Claude agent definition |
| `level` | Claude | Depth for `review`: `low`, `medium`, `high`, `xhigh` or `max`. `start` rejects a role that sets it |
| `sandbox` | Codex | `danger-full-access` (default), `workspace-write` or `read-only` |
| `ask_for_approval` | Codex | `never` (default), `on-request` or `untrusted` |
| `approvals_reviewer` | Codex | `auto_review` (default) or `user` |
| `summary` | Codex | Reasoning summary: `auto`, `concise`, `detailed` or `none` |
| `approval_mode` | OMP | `yolo`, `write`, `always-ask` or `always-ask-cached` |

Other options, such as `--cwd`, `--name` and `--wait`, can't be saved in a role.

`--config` and `--env` flags are merged with the role's tables. Any other flag replaces the role's value, including lists.

`queue` uses a role only if you pass `--role`, and applies only the settings it has flags for (see `thread queue --help`). Claude can't change settings on `queue`, and OMP can change only `model` and `effort`.

To check a role, run `thread start --role NAME --dry-run`, or `thread review` with the same flags. This catches unknown and unsupported keys, but the agent's own values, such as model IDs, aren't checked until launch.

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
