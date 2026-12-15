# How control works

`thread` doesn't run agents itself. It drives each one through that agent's own interface, so models, tools, permissions and background jobs stay with the agent.

Commands have the same names everywhere, but they can't always behave the same. When an agent doesn't support an operation, `thread` fails and says so.

| Agent | `thread` connects through | Main limit |
|---|---|---|
| [Claude Code](#claude-code) | The `claude` CLI's background sessions | Can't add input to a running turn |
| [Codex](#codex) | The shared Codex app-server | Can't reach sessions outside that server |
| [OMP](#omp) | A worker process or an optional extension | Control depends on how the session was opened |
| [Antigravity CLI](#antigravity-cli) | Nothing | Read-only |

## Claude Code

`thread` runs `claude --bg` to start a session and uses `claude agents`, `claude stop` and `claude rm` to manage it. It follows progress through Claude's job state and transcripts.

- **`steer` interrupts.** Claude can't accept input mid-turn, so `thread` stops the session and resumes it with your message. The step in progress is lost, and commands it started may keep running.
- **Launch settings are fixed.** Claude forks a copy if you resume with new flags, so follow-ups keep the original model, effort and permissions.
- **Prompts need a person.** If a session is waiting for approval, `thread` reports it. Answer with `claude attach`.
- **New directories need trust.** Open Claude in the directory once and accept the trust prompt before starting a worker there.
- **`release` removes the background session** but keeps the conversation, which you can reopen with `claude --resume ID`. Claude may delete the session's worktree.

Control is built for background sessions. Follow-ups to a session that's open in a terminal are untested.

## Codex

Codex can host many sessions in one shared app-server. `thread` connects to its local socket as another client, so it can join a running session and add input without interrupting it.

- **The server must be running.** Start it with `codex app-server daemon start`. A Codex process running outside the server can't be seen live or controlled, though its saved history is readable.
- **Codex doesn't wake for background jobs.** It won't continue when a background command finishes. Checking repeatedly uses a lot of tokens, so prefer Claude or OMP for long unattended monitoring.
- **`thread` can't answer approval requests.** It reports them as blockers.
- **`stop` may leave commands running.** `stop --kill-processes` asks Codex to end the commands it tracks for that session. Commands started by subagents or detached from Codex may survive.
- **Another client can get in first.** `queue` waits until the session is idle, but if another client starts work just before your message arrives, the message joins that work instead.
- **There's nothing to `release`,** because the server hosts the session and `thread` has no worker to close.

## OMP

OMP has no shared server for conversations. Each OMP process owns the session it has open, and another process can't simply join it. What `thread` can do therefore depends on who opened the session:

| Session | How `thread` reaches it | Control |
|---|---|---|
| Started by `thread` | A background worker running OMP in RPC mode | Full, but you can't attach a terminal |
| Saved and not open anywhere | `queue` resumes it in a new worker | Full once resumed |
| Open in your terminal, with the extension | A socket opened by the extension | Send, steer, wait and interrupt |
| Open any other way | None | Read-only |

### Workers

A worker is a background copy of `thread` that owns one OMP process and listens on a private local socket. It keeps running after the command that started it exits.

- **You can't attach to a running worker.** To continue in a terminal, run `thread release ID`, then the `resume` command it returns. Release refuses while work is active, so `wait` or `stop` first.
- **Workers can't ask you questions.** `thread` cancels any dialog OMP opens, so nothing is approved by accident. Choose an approval mode that suits unattended work.
- **OMP wakes only for jobs it manages.** A process started with a shell `&` won't wake the agent when it finishes.
- **`wait` doesn't follow named services.** A background command given a `name` is a long-lived service in OMP. It can still wake the agent, but OMP reports the session as settled while it runs, so `wait` returns early. Use an unnamed command to watch a job.

### Resuming a saved session

If two processes write to the same conversation, OMP can silently move one of them to a new session. Before resuming, `thread` checks that no other process owns the session, and it refuses if it can't tell. Close the session elsewhere and try again.

`thread` also refuses to resume:

- subagent sessions; message the main session instead
- sessions it launched with `--env`, `--append-system-prompt` or any `-c` setting except `providers.cacheWarming`. Those values may contain secrets, so `thread` doesn't save them, and resuming without them could loosen the session's restrictions.

Other sessions launched by `thread` resume with their original profile and restrictions. Sessions you started yourself use your current OMP defaults.

### Terminal extension

The extension lets `thread` work with a session while you keep using it in your terminal. It's optional, and workers don't need it.

```sh
thread omp install      # add --profile NAME for a named profile
thread omp status       # check the installed copy after updating thread
thread omp uninstall
```

Restart OMP in open terminals after installing, upgrading or uninstalling. If `status` reports `stale`, run `install` again.

- **The terminal remains yours.** `thread` can't answer questions or approvals, change the model or other settings, or close the session.
- **`queue` waits for your work too,** not just work sent by `thread`.
- **It opens your session to local programs.** Any process running as your user can read its activity, send prompts and interrupt it.

## Antigravity CLI

`thread` can read Antigravity sessions and show which are open. Control isn't implemented, and we haven't investigated whether it's possible.

## Compatibility

Some of these interfaces are internal or experimental, so an agent update can break them. `thread` was last tested with Claude Code 2.1.346, Codex 0.177.4, OMP 19.5.1 and Antigravity CLI 1.5.31. We don't know the oldest OMP version that supports resuming sessions.
