# thread

Read, search and control your local coding-agent sessions from one CLI. `thread` works with Claude Code, Codex, OMP and Antigravity CLI, and lets you or your agents:

- read any session by ID in one call, without hunting for transcript files
- see which agents are running, idle or waiting for you
- start workers, send follow-ups, wait for results and run code reviews

It's a single executable. Reading and searching work offline, with no agent running.

## Quick start

You need macOS or Linux, Go 1.26 or newer, and at least one supported agent installed and signed in.

Install the CLI:

```sh
git clone https://github.com/samuelhe52/thread.git
cd thread
./install.sh
```

This builds `thread` and puts it in `~/.local/bin`. You can delete the checkout afterwards.

Then install the [skill](skills/thread/SKILL.md) that teaches your agents to use it (needs Node.js, or [install it by hand](docs/guide.md#agent-skill)):

```sh
npx skills add samuelhe52/thread -g
```

Try it:

```sh
thread list            # recent sessions
thread read ID         # a session's prompts, replies and tool counts
thread live            # what's open right now
```

`thread live` skips agents that aren't installed or running. If a session is missing, try `thread live --agent codex` (or the relevant agent) to see [discovery diagnostics](docs/guide.md#live-sessions).

Restart your agents to load the skill. Then paste a session ID into one and ask about it.

## Supported features

| | Claude Code | Codex | OMP | Antigravity CLI |
|---|---|---|---|---|
| Read and search history | ✅ | ✅ | ✅ | ✅ |
| File changes and token usage | ✅ | ✅ | ✅ | ✅ |
| Live sessions | ✅ | Shared server only | [Most sessions](docs/guide.md#live-sessions) | ✅ Status may lag |
| Start, follow up, wait, stop | ✅ | ✅ | [Depends on session](docs/control.md#omp) | ❌ |
| Redirect active work | Interrupts, then resumes | ✅ | [Depends on session](docs/control.md#omp) | ❌ |
| Native code review | ✅ | ✅ | ✅ | ❌ |

[How control works](docs/control.md) explains how `thread` connects to each agent and what it can't do.

## Common commands

```sh
thread find 'flaky test' --since 7d         # which session talked about this?
thread grep ID 'pytest|FAILED'              # search inside one session
thread changes ID --diff                    # files it edited
thread usage --since 12h --by agent         # recorded token use

thread start --agent codex 'Investigate the failing build'
thread wait ID1 ID2 --any                   # until one finishes or needs you
thread result ID                            # latest reply
thread queue ID 'Now run the tests'         # follow up when it's idle
thread steer ID 'Focus on the failing test' # redirect active work
thread stop ID
thread review --agent claude --base main    # native code review
```

`ID` can be a full session ID or a unique prefix. Run `thread --help` for every command and `thread COMMAND --help` for its options.

> [!WARNING]
> By default, Claude and Codex workers have full access and never ask for permission (`bypassPermissions` and `danger-full-access`). OMP workers use your OMP defaults. Set [restrictions](docs/guide.md#permissions) before giving a worker untrusted input.

## Searching history

`find` searches user and assistant messages in sessions modified within the last 30 days, newest first. Try `thread find 'flaky test' --in user --since 7d` for a recent prompt and widen the window as needed. `-n` limits matching sessions. A miss can still scan the entire window.

For queries of three or more characters, the first search indexes dialogue as it goes. Later queries can skip unchanged sessions that cannot match. Searching tool calls, outputs or diffs also indexes those fields and can take longer. Shorter queries scan directly. Use `--no-cache` to bypass the index for one search.

The index lives under `thread/find` in the OS user cache directory (`~/Library/Caches/thread/find` on macOS). It stores searchable three-character fragments without message bodies or positions. Treat it as sensitive. To clear it, remove that directory while no searches are running. The next eligible search rebuilds it.

## Documentation

- [Guide](docs/guide.md): reading options, permissions, launch presets, skill installation and session locations
- [How control works](docs/control.md): how each agent is controlled, and the limits
- [Read benchmarks](BENCHMARKS.md): what `read` keeps and what it costs in tokens
- [Design records](docs-ai/README.md): why `thread` works this way

## Development

```sh
go run . --help
go test ./...
python3 -m unittest discover -s tests
```

## License

[MIT](LICENSE)
