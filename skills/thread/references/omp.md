# OMP

| Session | Control |
|---|---|
| Managed: started or resumed by `thread` | Full control; no TUI can attach |
| Foreground TUI with the `thread` extension | In place: `status`, `watch`, `result`, `wait`, `queue`, `steer`, `stop` |
| Saved, inactive main session | `queue` resumes it as a managed worker |
| Other running TUI or externally launched background session | Read only |

Absence from `live` doesn't prove a session is inactive. There is no `review` for OMP.

OMP wakes on background-job output or completion, and `wait` follows those wake-ups. Let the worker monitor its own jobs.

## Managed sessions

`queue` can change model or effort, not tier or launch configuration. If it refuses to resume a session, report the refusal. Don't kill another process, remove a lock or start a copy to work around it.

`stop` interrupts work but keeps the worker. `archive` and `stop --kill-processes` shut it down, retaining history. Archive your own disposable workers when finished, and archive a worker before reopening its conversation in a TUI.

## Foreground terminals

Install the extension only when the user asks: `thread omp install` (`--profile NAME` for a named profile), then restart OMP.

`queue` waits for the user's work too. `stop` interrupts without closing the terminal. Model and effort overrides, `archive` and `--kill-processes` are unsupported. Questions and approvals must be answered in the original terminal.
