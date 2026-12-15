# 001 — Read a session in one call: Action Log

## Timeline

| Date | Change | Ref |
| --- | --- | --- |
| 2026-12-06 | `read`, `meta`, `grep`, `changes`, `list` and `find` for Claude, Codex and OMP | `b54314b` |
| 2026-12-14 | Antigravity history | `b85b8d3` |
| 2026-12-15 | Ported from Python to Go | `0246950`, `80bec4f`, [003](../003-unified-control/000-plan.md) |

## Outcome & current state (as of 2026-12-15)

All four harnesses are readable. Parsing lives in `internal/history`. The original 20k default has been replaced by [12k](002-read-budget.md).

## Open issues

- Codex's built-in referenced-chat reader bypasses the skill, so those reads don't benefit.
- The effect on new sessions hasn't been compared with the 172 historical reads.
