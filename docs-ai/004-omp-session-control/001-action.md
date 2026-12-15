# 004 — OMP session control: Action Log

## Timeline

| Date | Change | Ref |
| --- | --- | --- |
| 2026-12-15 | Managed RPC workers | `1557fd8` |
| 2026-12-15 | Survive disconnects and follow-ups | `98ab872` |
| 2026-12-15 | Resume inactive sessions (P0) and control foreground terminals (P1) | `24a3f47` |

## Outcome & current state (as of 2026-12-15)

P0 is in `internal/omp/resume.go` and `worker.go`; P1 is in `foreground.js` and `install.go`. Archive a managed worker before opening its conversation in OMP, because no terminal can attach to it.

## Evidence

Both routes passed against native OMP 19.5.1 with isolated stores and a local test provider, including refusal to take an owned session, user input alongside queued work, and `/new`.

- OMP's prompt call can wait for the whole generation. Foreground `queue` returns on the first `agent_start` instead.
- An idle agent isn't necessarily finished. The extension keeps a turn open while OMP reports `willContinue` or `awaitingAsyncWork`.
- A conversation can still move on its first write after every ownership check passes. `test_omp_queue_detects_move_on_first_write_without_resubmitting` covers this.

## Open issues

- **P2 remains deferred.** P0 and P1 are done, so it can be reconsidered.
- **`thread review --agent omp` gives the wrong reason.** It says OMP has no built-in review command. OMP has `/review`, which prompts reviewer subagents; `thread` just doesn't integrate it.
- **Upgrading `thread` doesn't update an installed extension.** It is a copy with no version check. Run `thread omp install` again and restart OMP.
- A full conversation through a real model provider hasn't been tested since resume and foreground control landed.
