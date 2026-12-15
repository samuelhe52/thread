# thread

Read, search and control your local coding-agent sessions from one CLI. `thread` works with Claude Code, Codex, OMP and Antigravity CLI, and lets you or your agents:

- read any session by ID in one call, without hunting for transcript files
- see which agents are running, idle or waiting for you
- start workers, send follow-ups, wait for results and run code reviews

It's a single executable. Reading and searching work offline, with no agent running.

## Quick start

You need macOS or Linux, Go 1.26 or newer, and at least one supported agent installed and signed in.

```sh
git clone https://github.com/samuelhe52/thread.git
cd thread
./install.sh --skills
```

This installs `thread` in `~/.local/bin` and links the [agent skill](skills/thread/SKILL.md) into the agent directories it finds, replacing any existing link named `thread`. Leave out `--skills` to install only the CLI. Keep the checkout, because the skill links point to it. To update, pull and run `./install.sh` again.

Try it:

```sh
thread list            # recent sessions
thread read ID         # a session's prompts, replies and tool counts
thread live            # what's open right now
```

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

## Documentation

- [Guide](docs/guide.md): reading options, permissions, launch presets, skill links and session locations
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
