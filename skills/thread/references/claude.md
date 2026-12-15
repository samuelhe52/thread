# Claude Code

`thread start --agent claude --cwd DIR PROMPT` launches an ordinary `claude --bg` session. The directory must already be trusted. If not, ask the user to open Claude there once and accept trust. The default permission mode is `bypassPermissions`. `thread models --agent claude` lists aliases and effort levels.

Claude supports native background tasks. `waitingOnTasks` is not done: `wait` includes subsequent wake-ups. A blocked session needs a person; report `needs` and the `claude attach SHORT_ID` command.

Launch settings, including the model, effort, tier and permissions, stay fixed. Prefer `queue` for follow-ups. **`steer` stops and continues the session**, losing the in-flight step; commands it launched may remain alive. Don't retry automatically if Claude reports starting a copy.

## Review

`thread review --agent claude --cwd DIR --base main` uses `/code-review`. Omit the target for uncommitted changes. Use just one of `--base`, `--commit` or, only when necessary, minimal `--instructions`. Don't restate the reviewer's instructions. Pass `--level` only when asked; review depth governs reviewer effort. Review defaults to standard speed.

After a timeout, the review continues. Use `thread wait ID`, then `thread result ID` for `review` and any structured `findings`. On normal completion the controller stops the parent so it doesn't act on the review.

## Stop and resume

`stop` stops the session but preserves resumability. `--kill-processes` also signals descendants. `archive` removes the session from `claude agents` and prevents attaching; the transcript remains usable with `claude --resume ID`. Don't archive sessions the user wants to attach to.
