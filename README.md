# thread

`thread` reads local Claude Code, Codex, OMP and Antigravity CLI sessions by ID. It also launches and controls Claude, Codex and OMP workers, runs native code reviews, and reports recorded token use. Antigravity is read-only.

History commands work without a running controller. The Go executable reads compressed transcripts and SQLite indexes directly; it doesn't require Python, `zstd`, `c3tl` or `codexctl`.

## Why

Agents asked to read a pasted session id used to take a median of 3 tool calls and 16.8k characters per read: they searched for the file, wrote a one-off parser, and often re-read output that had spilled. On the same 172 historical reads, `thread read` returns at most 20k characters in one call, 2.6M characters in total against the 5.5M those agents pulled in.

## Install

```sh
git clone https://github.com/samuelhe52/thread.git
cd thread
./install.sh
```

Build on macOS or Linux with Go 1.26 or newer. The installer puts a standalone executable in `~/.local/bin`. Set `THREAD_BIN_DIR` to change that location. Run `./install.sh` again after updating the source. For development, `go run . --help` runs the checkout without installing it.

Install and authenticate each harness you want to control. Claude requires background sessions, Codex requires its shared app-server daemon, and OMP requires RPC with native session settlement.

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
thread grep 019ae7c2 -F 'items[0]'        # literal text; regex mode uses Go syntax (no lookaround or backreferences)
thread changes 019ae7c2 --diff            # files changed through file tools, with diffs
thread live                               # open sessions, including idle ones
thread live --running --here              # working in this directory or below
thread live --waiting --json              # waiting for a person
thread list --running                     # working or waiting, most recent 15
thread find 'reward hacking' --since 7d   # which thread talked about this?
```

`REF` can be a full id, a unique prefix of 6 or more hex characters, a `codex://threads/<id>` link, a transcript path, a thread title, or a pasted message that contains a full id. Add `--agent claude|codex|omp|agy` to search one store, and `--json` for machine-readable output.

### Launch and control

```sh
thread start --agent omp --compact-at 150k --cwd . 'Investigate the failing build'
thread start --role worker --dry-run
thread status ID
thread wait ID1 ID2 --any       # first settlement or blocker
thread wait ID1 ID2 --all       # default; stop early on a blocker
thread wait ID --seconds 120
thread result ID
thread watch ID --seconds 15
thread steer ID 'Focus on the failing check'
thread queue ID 'Now run the regression tests'
thread stop ID
thread archive ID
thread review --agent codex --base main
thread models --agent claude
thread roles
```

Control commands return JSON. Save `threadId` from `start`. The CLI resolves later commands by ID, unique prefix or exact runtime name. Check `turnStatus`, errors and `finished`; a reply alone doesn't prove completion. A multi-wait reports results in input order. `pending` means the observation ended before that result was collected. Omit already-handled IDs from your next `--any`. Waits without `--seconds` have no deadline. Cancelling a wait doesn't cancel a worker.

`start`, `queue` and `steer` accept `-` for a message on stdin. `start --wait SECONDS` waits for the initial result. `queue` waits for previous work before submitting; `steer` redirects active work. Use `thread COMMAND --help` for options.

**Permissions:** by default, Claude launches with `bypassPermissions` and Codex with `danger-full-access` and approvals `never`. Choose restrictions explicitly for untrusted work. `stop --kill-processes` and `archive` can terminate processes. Remote jobs may survive.

| Harness | Differences |
|---|---|
| [Claude Code](skills/thread/references/claude.md) | `steer` interrupts then resumes. Launch flags are fixed. A timed-out review continues. |
| [Codex](skills/thread/references/codex.md) | `steer` adds input in-turn. A timed-out review may still be running. Saved permissions and overrides use `$XDG_STATE_HOME/codexctl/threads.json` (default `~/.local/state/codexctl/threads.json`). |
| [OMP](skills/thread/references/omp.md) | `start` creates a private RPC worker. `queue` can resume an inactive conversation. An optional extension lets you control a foreground terminal in place. |

### OMP sessions

`thread queue ID MESSAGE` continues a managed worker or a connected foreground session. For a saved, inactive main session it launches a managed worker in the recorded working directory. Use the session ID or a unique prefix. `wait` includes background work that can wake the agent. `archive` closes a managed worker without deleting its history.

On resume, OMP restores the saved model. Sessions without a recorded `thread` launch use current OMP defaults for permissions. For managed launches, `thread` saves the profile, tool and approval restrictions and other reusable settings under `$XDG_STATE_HOME/thread/omp` (default `~/.local/state/thread/omp`). It refuses automatic resume for launches with `--env`, `--append-system-prompt` or `-c` settings other than `providers.cacheWarming` rather than save sensitive values or silently drop settings.

To let `thread` interact with an open OMP terminal, install the extension and restart OMP:

```sh
thread omp install                  # default profile
thread omp install --profile work   # named profile
```

The extension allows local processes running as your user to read live activity, submit prompts and interrupt work. It does not publish a sharing link. `status`, `watch`, `result`, `wait`, `queue`, `steer` and `stop` work alongside the terminal user. Answer questions and approvals, change settings and close the session in the terminal. `archive` and `stop --kill-processes` are refused. To disable the extension, remove the file at the printed path and restart OMP.

A mesh listing alone doesn't grant control. Externally launched background sessions are unsupported. You can't attach an OMP terminal to a managed worker; archive it before reopening the conversation with `omp --resume ID`.

### Roles and launch settings

Define roles in `~/.config/thread/roles.toml` or `$XDG_CONFIG_HOME/thread/roles.toml`. Existing Codex presets can be copied here with `agent = "codex"` added to each role.

```toml
default_role = "worker"

[roles.worker]
agent = "omp"
effort = "high"
tier = "default"
compact_at = 150000

[roles.worker.config]
"providers.cacheWarming" = "off"

[roles.review]
agent = "codex"
sandbox = "read-only"
```

Explicit flags override role values. `--compact-at` requests automatic compaction, not a hard token ceiling. Claude accepts 100k to 1M. Use `--dry-run` to inspect resolved launch options before sending work. Use repeated `-c KEY=VALUE` for native overrides (JSON values or strings). `--env` applies to Codex shell commands, Claude settings or the OMP process. Don't put secrets in presets or command lines: native settings and session state can persist them.

### Usage

```sh
thread usage ID
thread usage ID1 ID2 --by session --json
thread usage --since 12h --by agent
thread usage --agent omp --since 7d --by model
```

Counts come from the selected transcripts, not billing data. With no IDs, `usage` scans indexed sessions, including separately indexed subagents. A parent ID doesn't expand to its children. Input includes cached tokens and cache writes; output includes reasoning where reported. Missing counters are unknown. JSON includes coverage counts and available timestamped quota readings.

### What `read` shows

- **Header:** title, cwd, branch, model, start and last activity, status (running, idle, waiting on a person, interrupted), turn and tool-call counts, compactions, changed files, related threads (spawned subagents, continuations, ids mentioned in messages), images and attachments, PR links, and the transcript path.
- **Turns:** every user message (queued and mid-turn messages are marked), assistant text, and one line per tool call. Failed calls are marked `✗` with their exit code.
- **Footer:** what was trimmed and the commands that read it back, plus a `--since` command for picking up new activity later.

When the view is over budget, `read` shortens older material first. Tool calls are summarized, then intermediate messages are shortened, and old turns are omitted only as a last resort, with a pointer to `--turns`. The newest two turns stay intact unless they alone exceed the budget. In that case the middle of the turn is skipped, and the prompt, the first and last steps, and the final reply are kept.

### Live sessions

`live` reads Claude's process registry, the shared Codex app server (`CODEXCTL_SOCK`), the OMP mesh (`OMP_DAEMON_DIR`), managed OMP workers and connected OMP terminals. It doesn't start daemons. Standalone Codex sessions and OMP instances outside all three discovery sources aren't visible.

For Antigravity, `thread live --agent agy` checks which conversations `agy conversations list` reports as open, then uses the saved summary to distinguish running from idle. That summary can lag. `open` means the session is present but its activity is unknown. `live --waiting` includes questions, approvals and plan reviews in connected OMP terminals. Mesh-only OMP sessions and AGY don't report a separate waiting-for-input state.

Use `--agent` to query just one runtime, `--cwd` to select a directory tree, or `--all` to include subagents. `live` and `list --running` report unavailable runtimes on stderr and keep results from the others. Ordinary `list`, `read`, and `meta` still work offline: `running?` means a recent unfinished turn, not confirmed activity.

### Stores

| Agent | Where | Notes |
|---|---|---|
| Claude Code | `~/.claude/projects/*/<id>.jsonl` (`CLAUDE_CONFIG_DIR`) | Follows the live branch after rewinds; reads the live session registry for status. |
| Codex | `~/.codex/sessions`, `~/.codex/archived_sessions` (`CODEX_HOME`) | `.jsonl` and `.jsonl.zst`; joins paginated history segments; titles, branch and subagent edges come from `state_5.sqlite`, opened read-only. |
| OMP | `~/.omp/agent/sessions` (`THREAD_OMP_DIR` takes precedence over `PI_CODING_AGENT_DIR`) | Follows the live branch; tool intents are shown. |
| Antigravity CLI (`agy`) | `~/.gemini/antigravity-cli/brain/<id>/.system_generated/logs` | Reads full JSONL transcripts or chunks, falling back to compact logs. History works without the `agy` executable. Conversations without a local transcript are not searchable. |

## Tests

```sh
go test ./...
python3 -m unittest discover -s tests
```

## License

MIT
