# 002 — Live session discovery: Action Log

## Timeline

| Date | Change | Ref |
| --- | --- | --- |
| 2026-12-14 | `thread live` for Claude, Codex and OMP | `ad0db2b` |
| 2026-12-14 | `list`, `read` and `meta` prefer runtime status | `2a689a1` |
| 2026-12-14 | Antigravity presence and activity | `b85b8d3` |

## Outcome & current state (as of 2026-12-15)

Discovery lives in `internal/history/live.go`. OMP also reports managed workers and [connected terminals](../004-omp-session-control/000-plan.md). Only connected terminals can show that they're waiting for a person.

## Evidence

A real Antigravity session showed as running while it generated and disappeared from `live` afterwards. It also exposed a bug: Antigravity leaves its timestamp at year 1 during the first turn, which hid the session from `--since`. `test_first_turn_zero_time_does_not_hide_running_session` covers the fallback.
