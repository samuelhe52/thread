# OMP

| Session | Control |
|---|---|
| Managed: started or resumed by `thread` | Full control; no TUI can attach |
| Foreground TUI with the `thread` extension | In place: `status`, `watch`, `result`, `wait`, `queue`, `steer`, `stop` |
| Saved, inactive main session | `queue` resumes it as a managed worker |
| Other running TUI or externally launched background session | Read only |

Absence from `live` doesn't prove a session is inactive.

OMP wakes on background-job output or completion, and `wait` follows those wake-ups. Let the worker monitor its own jobs.

`wait` doesn't follow named services (background commands given a `name`). They can still wake the worker, but the session reports `finished` while they run. Have workers watch jobs with unnamed commands, and check the last message before releasing a worker that started a service.

## Review

`thread review --agent omp` runs native `/review` in a fresh managed worker. The default covers staged and unstaged changes. Use a branch from OMP's picker for `--base`, a Git revision for `--commit`, or `--instructions` for the custom review editor. OMP includes the uncommitted diff with custom instructions when available. Leave the `task` tool available for OMP's reviewers.

On timeout, collect the same worker's `review` with `wait`. Release it when finished.

## Managed sessions

`queue` can change model or effort, not tier or launch configuration. If it refuses to resume a session, report the refusal. Don't kill another process, remove a lock or start a copy to work around it.

`stop` interrupts work but keeps the worker. `release` shuts down an idle worker and keeps its history. It refuses while work is active or OMP still expects a wake-up, so `wait` or `stop` first. `stop --kill-processes` shuts the worker down even mid-turn.

Release your own workers readily: `queue` can normally bring one back. It can't if the session was launched with `--env`, `--append-system-prompt` or `-c` settings other than `providers.cacheWarming`, so keep those until you're sure no follow-up is needed.

When the user wants to continue in a terminal, release the worker and give them the returned `resume` command. It includes the profile, which `omp --resume ID` alone would miss.

## Foreground terminals

`thread omp status` checks the installed copy. `thread status ID` checks the version running in a connected terminal. If only the running version is stale, restart OMP.

Change the extension only when the user asks. Use `thread omp install` to install or upgrade and `thread omp uninstall` to remove it. Restart OMP in affected terminals after either change. All three extension commands accept `--profile NAME`.

`queue` waits for the user's work too. `stop` interrupts without closing the terminal. Model and effort overrides, `release` and `--kill-processes` are unsupported. Questions and approvals must be answered in the original terminal.
