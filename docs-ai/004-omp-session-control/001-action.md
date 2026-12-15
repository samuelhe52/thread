# 004 — OMP session control: Action Log

## Timeline

| Date | Change | Ref |
| --- | --- | --- |
| 2026-12-15 | Managed RPC workers | `1557fd8` |
| 2026-12-15 | Survive disconnects and follow-ups | `98ab872` |
| 2026-12-15 | Resume inactive sessions (P0) and control foreground terminals (P1) | `24a3f47` |

## Outcome & current state (as of 2026-12-16)

P0 is in `internal/omp/resume.go` and `worker.go`. P1 is in `foreground.js` and `install.go`. The maintainer closed interactive attachment (P2) as not planned on 2026-12-16. To take over in a terminal, run `thread release ID` and then the command it returns ([007](../007-release/000-plan.md) replaced `archive`).

## Evidence

Both routes passed against native OMP 19.5.1 with isolated stores and a local test provider, including refusal to take an owned session, user input alongside queued work, and `/new`.

- OMP's prompt call can wait for the whole generation. Foreground `queue` returns on the first `agent_start` instead.
- An idle agent isn't necessarily finished. The extension keeps a turn open while OMP reports `willContinue` or `awaitingAsyncWork`.
- A conversation can still move on its first write after every ownership check passes. `test_omp_queue_detects_move_on_first_write_without_resubmitting` covers this.

On 2026-12-15 a runner tested `5c54c0b` with OMP 19.5.1 and `openai-codex/gpt-6.1-terra` in isolated stores. One conversation retained context through a managed follow-up, archive and resume, native terminal input, a prompt queued during that input, then a final managed resume. All six waits settled and the replies matched the saved transcript. The run used no tools and did not exercise approvals, compaction or long-running jobs.

## Resolved

- [002](002-extension-upgrades.md) adds version checks and corrects the review error. OMP has `/review`. Integration with `thread review` shipped in [006](../006-omp-review/000-plan.md).
