# OMP

| Session | Control |
|---|---|
| Managed: started or resumed by `thread` | Full worker control; no TUI can attach |
| Foreground TUI with the `thread` extension | In place: `status`, `watch`, `result`, `wait`, `queue`, `steer`, `stop` |
| Saved, inactive main session | `queue` resumes it as a managed worker |
| Other running TUI or externally launched background session | Read only |

`live` sees managed workers, connected terminals and peers in the OMP mesh. Absence from `live` doesn't prove a session is inactive.

OMP wakes on background-job output or completion. Let the worker monitor its own jobs and handle failures; don't watch its logs or take them over. `wait` follows those wake-ups, not just the first assistant reply. `queue` waits for prior work; `steer` requires active work. After a disconnect or uncertain submission, check `status` and saved history before sending again.

## Managed sessions

`thread start --agent omp --cwd DIR PROMPT` starts a private RPC worker that survives client disconnects. `thread models --agent omp` lists models. `--tools none` disables tools. `--approval-mode`, `--profile` and `-c` apply at launch. For usage-sensitive OpenAI workers, a role can set standard tier and `providers.cacheWarming = "off"`. OMP can spend the same provider quota as another harness.

`queue ID MESSAGE` can change model or effort, not tier or launch configuration. For an inactive main session it resumes in the recorded cwd. If ownership or launch restrictions prevent resume, report the refusal. Don't kill another process, remove a lock or start a copy to work around it.

`stop` interrupts work but keeps the worker. `archive` and `stop --kill-processes` shut it down, retaining history. Archive your own disposable workers when finished. To reopen a managed conversation in a TUI, first close its worker with `archive`.

## Foreground terminals

Only when the user requests installation, run `thread omp install` for the default profile or `thread omp install --profile NAME` for a named profile. Restart OMP to load the extension. The user can keep working in the original terminal.

`queue` waits for the user's work too. `stop` interrupts without closing the terminal. Model and effort overrides, `archive` and `--kill-processes` are unsupported. Report blockers and ask the user to answer in the original terminal.

There is no `thread review` for OMP.
