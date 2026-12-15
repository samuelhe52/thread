# thread

`thread` reads local Claude Code, Codex, OMP and Antigravity CLI sessions by ID. It also launches and controls Claude, Codex and OMP workers, runs native code reviews, and reports recorded token use. Antigravity is read-only.

It is a single executable with no other dependencies. Reading and searching history works offline, without the harness running.

## Why

Across 172 historical reads, agents given a session ID used a median of 3 tool calls and 16.8k characters per read. They searched for the file, wrote a one-off parser, and often re-read output that had spilled. `thread read` gives them a first look in one call, capped at 12k characters by default.

## Install

```sh
git clone https://github.com/samuelhe52/thread.git
cd thread
./install.sh
```

Build on macOS or Linux with Go 1.26 or newer. The installer puts a standalone executable in `~/.local/bin`. Set `THREAD_BIN_DIR` to change that location. Run `./install.sh` again after updating the source. For development, `go run . --help` runs the checkout without installing it.

Install and authenticate each harness you want to control. Claude requires background sessions, Codex requires its shared app-server daemon, and OMP requires RPC with native session settlement.

### Agent skill

The [thread skill](skills/thread/SKILL.md) teaches agents how to read and control sessions. Run `./install.sh --skills` to install the CLI and link the skill in one step. Plain `./install.sh` records this checkout as the skill source and leaves agent links alone.

```sh
thread skills list                                # inspect targets and link destinations
thread skills install                             # link into detected agent directories
thread skills install --target claude --target omp
thread skills install --scope project --target agents
thread skills path                                # print the checkout's skills/thread path
thread skills uninstall --target omp              # keep the OMP extension
```

Targets are `claude` (`~/.claude`), `codex` (`~/.codex`), `agents` (`~/.agents`), `omp` (`~/.omp/agent`) and `agy` (`~/.gemini/antigravity-cli`). Each link is named `skills/thread` under that directory. Install and uninstall default to existing agent directories. Repeat `--target` to select specific ones, including missing directories to create on install. Add `--json` for scripts.

**Check `thread skills list` before replacing existing links.** Install repairs broken links and replaces links to other sources. Uninstall removes selected symlinks, including manual ones. Both commands refuse real files and directories. Restart affected agents to reload skills.

Each link points directly to this checkout. Edits and pulls update the skill without rebuilding. If you move the checkout, rerun `./install.sh` there and repeat the relevant `thread skills install` commands. Set `THREAD_SKILLS_DIR` to an absolute `skills` directory to override the recorded source.

Use `--scope project` for the Git root containing the current directory or `--path DIR`. Project targets use `.claude`, `.codex` and `.agents` (shared by `agents`, `omp` and `agy`). These links contain machine-specific paths. Check `git status` before committing.

## Usage

```sh
thread read 019ae7c2                      # messages and tool counts (≤12k chars)
thread read 019ae7c2 --tools              # individual calls without their output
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
thread release ID              # close an idle worker, keep its conversation
thread review --agent codex --base main
thread review --agent omp --commit HEAD
thread models --agent claude
thread roles
```

Control commands return JSON. `finished` means the work settled, not that it succeeded. In a multi-session wait, `pending` means that result wasn't collected. Waits have no deadline unless you pass `--seconds`, and cancelling a wait doesn't cancel the worker.

`start`, `queue` and `steer` accept `-` for a message on stdin. `queue` waits for previous work before submitting; `steer` redirects active work. Use `thread COMMAND --help` for options.

**Permissions:** by default, Claude launches with `bypassPermissions` and Codex with `danger-full-access` and approvals `never`. Choose restrictions explicitly for untrusted work. `stop --kill-processes` and `release` can terminate processes. Remote jobs may survive.

| Harness | Differences |
|---|---|
| [Claude Code](skills/thread/references/claude.md) | `steer` interrupts, then resumes. Launch settings are fixed. |
| [Codex](skills/thread/references/codex.md) | `steer` adds input to the running turn. |
| [OMP](skills/thread/references/omp.md) | `queue` can resume an inactive conversation. An optional extension controls a foreground terminal. `review` runs OMP's native `/review` in a managed worker. |

### OMP sessions

`thread review --agent omp` reviews staged and unstaged changes. Use `--base BRANCH` for a merge-base comparison, `--commit REV` for one commit, or `--instructions TEXT` for OMP's custom review. No foreground extension is needed. The JSON includes `target` and, on success, `review`. If the wait expires, run `thread wait ID` to collect the review. Release the worker when finished.

`thread queue ID MESSAGE` continues a managed worker or connected terminal, or resumes a saved, inactive main session as a managed worker in its recorded directory. To continue in your own terminal, run `thread release ID`, then the `resume` command it returns. Release refuses while work is active, so `wait` or `stop` first.

A resumed session keeps its saved model and, if `thread` launched it, its profile and restrictions. Otherwise it uses current OMP permission defaults. Sessions launched with `--env`, `--append-system-prompt` or `-c` settings other than `providers.cacheWarming` can't be resumed automatically, because `thread` doesn't save those values.

To let `thread` interact with an open OMP terminal, install the extension and restart OMP:

```sh
thread omp install                  # default profile
thread omp install --profile work   # named profile
```

After updating `thread`, run `thread omp status` (add `--profile work` for a named profile). It checks the file without changing it. If `extensionStatus` is `stale`, rerun the matching install command and restart OMP. If the file is `current` but `thread status ID` reports a `stale` extension in a running terminal, just restart that terminal's OMP session.

The extension lets local processes running as your user read live activity, submit prompts and interrupt work. Questions, approvals, settings changes and closing the session stay in the terminal.

To remove the extension, run `thread omp uninstall` (or `thread omp uninstall --profile work`). Restart OMP in any open terminals using that profile to disable foreground control. Managed workers and saved conversations are unaffected.

Other running OMP sessions are read-only.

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

Explicit flags override role values. `--compact-at` requests automatic compaction, not a hard token ceiling. Claude accepts 100k to 1M. Use `--dry-run` to inspect the resolved options. Don't put secrets in presets or command lines: native settings and session state can persist them.

### Usage

```sh
thread usage ID
thread usage ID1 ID2 --by session --json
thread usage --since 12h --by agent
thread usage --agent omp --since 7d --by model
```

Counts come from the selected transcripts, not billing data. With no IDs, `usage` scans indexed sessions, including separately indexed subagents. A parent ID doesn't expand to its children. Input includes cached tokens and cache writes; output includes reasoning where reported. Missing counters are unknown, not zero.

### What `read` shows

`read` groups successful tool calls by turn and lists failed and pending calls individually. Use `--tools` for individual calls, `--outputs` to include their results and diffs, or `--full` for all of that without clipping.

When space runs short, the default view prioritizes the latest prompt and reply. With `--tools` or `--outputs`, calls stay individual. If they still don't fit after trimming the conversation and clipping outputs, `read` omits the oldest calls and reports how many. Use `--turns N --tools --budget 0` to see every call in one turn.

See the [read benchmarks](BENCHMARKS.md) for how the default affects token use and which details survive trimming.

### Live sessions

`live` doesn't start runtimes. Standalone Codex sessions aren't visible, and neither are OMP sessions outside its mesh unless `thread` manages them or the extension is installed. Unavailable runtimes are reported on stderr.

`open` means the session is present but its activity is unknown. Antigravity status can lag. `--waiting` can't detect Antigravity sessions or OMP sessions known only through the mesh. In ordinary `list`, `read` and `meta` output, `running?` means a recent unfinished turn, not confirmed activity.

### Stores

| Agent | Where | Override |
|---|---|---|
| Claude Code | `~/.claude/projects` | `CLAUDE_CONFIG_DIR` |
| Codex | `~/.codex/sessions`, `~/.codex/archived_sessions` | `CODEX_HOME` |
| OMP | `~/.omp/agent/sessions` | `THREAD_OMP_DIR`, then `PI_CODING_AGENT_DIR` |
| Antigravity CLI (`agy`) | `~/.gemini/antigravity-cli/brain` | |

Antigravity conversations without a local transcript aren't searchable.

## Tests

```sh
go test ./...
python3 -m unittest discover -s tests
```

## License

MIT
