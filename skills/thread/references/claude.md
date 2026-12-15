# Claude Code

The launch directory must already be trusted. If not, ask the user to open Claude there once and accept trust. The default permission mode is `bypassPermissions`.

`waitingOnTasks` is not done: `wait` includes subsequent wake-ups. A blocked session needs a person; report its `needs` and attach command.

Launch settings, including model, effort, tier and permissions, stay fixed. Prefer `queue` for follow-ups. **`steer` stops and continues the session**, losing the in-flight step; commands it launched may remain alive. Don't retry automatically if Claude reports starting a copy.

## Review

Pass `--level` only when asked. A timed-out review continues; collect it with `wait`, then `result`. The session is stopped after a completed review so it doesn't act on the findings.

## Stop and archive

`stop` keeps the session resumable; `--kill-processes` also ends its child processes. `archive` prevents attaching, so don't archive sessions the user wants to attach to. The transcript still works with `claude --resume ID`.
