# thread

`thread` reads a Claude Code, Codex, OMP or Antigravity CLI session when all you have is its id. It finds the transcript and returns a compact view of it that fits in an agent's context. Most of the time one call is enough to see what the thread asked for, what it did, and where it stopped.

It is one Python file with no dependencies beyond Python 3.11+. It reads `.jsonl.zst` Codex rollouts with Python 3.14's `compression.zstd`, or with the `zstd` binary on older Pythons. It only reads; it never writes to any session store.

## Why

Agents asked to read a pasted session id used to take a median of 3 tool calls and 16.8k characters per read: they searched for the file, wrote a one-off parser, and often re-read output that had spilled. On the same 172 historical reads, `thread read` returns at most 20k characters in one call, 2.6M characters in total against the 5.5M those agents pulled in.

## Install

```sh
git clone https://github.com/samuelhe52/thread.git
cd thread
./install.sh
```

The installer symlinks `thread` into `~/.local/bin`. Set `THREAD_BIN_DIR` to change that location.

### Agent skill

The bundled [thread skill](skills/thread/SKILL.md) tells agents to use `thread` whenever a session id is pasted, instead of searching the stores by hand. `install.sh` doesn't install it; link it into each agent that should use it. Run these commands from the repository root.

```sh
ln -s "$PWD/skills/thread" ~/.claude/skills/thread          # Claude Code
ln -s "$PWD/skills/thread" ~/.agents/skills/thread          # Codex
ln -s ~/.claude/skills/thread ~/.omp/agent/skills/thread    # OMP
```

Restart the agent to discover the skill.

## Usage

```sh
thread read 019ae7c2                      # header, every prompt, assistant text, one line per tool call (≤20k chars)
thread read 019ae7c2 --turns 5 --outputs  # one turn with tool output and diffs
thread read 019ae7c2 --since 2026-12-06T10:02:11Z   # only what happened after a previous read
thread meta 019ae7c2                      # header plus one line per turn
thread grep 019ae7c2 'pytest|FAILED'      # search messages, tool calls, outputs and diffs
thread changes 019ae7c2 --diff            # files changed through file tools, with diffs
thread live                               # open sessions, including idle ones
thread live --running --here              # working in this directory or below
thread live --waiting --json              # waiting for a person
thread list --running                     # working or waiting, most recent 15
thread find 'reward hacking' --since 7d   # which thread talked about this?
```

`REF` can be a full id, a unique prefix of 6 or more hex characters, a `codex://threads/<id>` link, a transcript path, a thread title, or a pasted message that contains a full id. Add `--agent claude|codex|omp|agy` to search one store, and `--json` for machine-readable output.

### What `read` shows

- **Header:** title, cwd, branch, model, start and last activity, status (running, idle, waiting on a person, interrupted), turn and tool-call counts, compactions, changed files, related threads (spawned subagents, continuations, ids mentioned in messages), images and attachments, PR links, and the transcript path.
- **Turns:** every user message (queued and mid-turn messages are marked), assistant text, and one line per tool call. Failed calls are marked `✗` with their exit code.
- **Footer:** what was trimmed and the commands that read it back, plus a `--since` command for picking up new activity later.

When the view is over budget, `read` shortens older material first. Tool calls are summarized, then intermediate messages are shortened, and old turns are omitted only as a last resort, with a pointer to `--turns`. The newest two turns stay intact unless they alone exceed the budget. In that case the middle of the turn is skipped, and the prompt, the first and last steps, and the final reply are kept.

### Live sessions

`live` reads Claude's process registry, the shared Codex app server (`CODEXCTL_SOCK`), and the OMP mesh (`OMP_DAEMON_DIR`). It doesn't start daemons. Standalone Codex sessions and OMP instances outside the mesh aren't visible.

For Antigravity, `thread live --agent agy` checks which conversations `agy conversations list` reports as open, then uses the saved summary to distinguish running from idle. That summary can lag. `open` means the session is present but its activity is unknown. Neither AGY nor OMP reports a separate waiting-for-input state here.

Use `--agent` to query just one runtime, `--cwd` to select a directory tree, or `--all` to include subagents. `live` and `list --running` report unavailable runtimes on stderr and keep results from the others. Ordinary `list`, `read`, and `meta` still work offline: `running?` means a recent unfinished turn, not confirmed activity.

### Stores

| Agent | Where | Notes |
|---|---|---|
| Claude Code | `~/.claude/projects/*/<id>.jsonl` (`CLAUDE_CONFIG_DIR`) | Follows the live branch after rewinds; reads the live session registry for status. |
| Codex | `~/.codex/sessions`, `~/.codex/archived_sessions` (`CODEX_HOME`) | `.jsonl` and `.jsonl.zst`; joins paginated history segments; titles, branch and subagent edges come from `state_5.sqlite`, opened read-only. |
| OMP | `~/.omp/agent/sessions` (`THREAD_OMP_DIR`) | Follows the live branch; tool intents are shown. |
| Antigravity CLI (`agy`) | `~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs` | Reads full JSONL transcripts or chunks, falling back to compact logs. History works without the `agy` executable. Conversations without a local transcript are not searchable. |

## Tests

```sh
python3 -m unittest discover -s tests
```

## License

MIT
