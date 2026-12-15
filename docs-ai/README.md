# thread design and decision records

This directory records why `thread` is built this way and which limits are deliberate. Use the [workflow](workflow.md) for substantial features and decision-shaping fixes. Ordinary tasks don't need a record.

Entries 001–004 were backfilled on 2026-12-15 from the design discussions, Git history and current source. Their test results are the ones reported when the work was done.

| ID | Anchor date | Topic / plan | Status | Outcome |
| --- | --- | --- | --- | --- |
| 001 | 2026-12-06 | [Read a session in one call](001-session-reader/000-plan.md) | Implemented | [Action](001-session-reader/001-action.md), [12k default and tool summaries](001-session-reader/002-read-budget.md) |
| 002 | 2026-12-14 | [Live session discovery](002-live-discovery/000-plan.md) | Implemented | [Action](002-live-discovery/001-action.md) |
| 003 | 2026-12-15 | [One CLI to read and control sessions](003-unified-control/000-plan.md) | Implemented | [Action](003-unified-control/001-action.md) |
| 004 | 2026-12-15 | [OMP session control](004-omp-session-control/000-plan.md) | P0 and P1 implemented, P2 closed as not planned, P3 unsupported | [Action](004-omp-session-control/001-action.md) |
| 005 | 2026-12-16 | [Link the agent skill to the checkout](005-skill-installation/000-plan.md) | Superseded by 002 | [Action](005-skill-installation/001-action.md), [external installer](005-skill-installation/002-external-installer.md) |
| 006 | 2026-12-16 | [Native OMP review](006-omp-review/000-plan.md) | Implemented | [Action](006-omp-review/001-action.md) |
| 007 | 2026-12-16 | [Release workers instead of archiving](007-release/000-plan.md) | Implemented | [Action](007-release/001-action.md) |
| 008 | 2026-12-16 | [Incremental history search](008-search/000-plan.md) | Implemented | [Action](008-search/001-action.md) |
