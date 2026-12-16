# 002 — Live session discovery: Plan

| | |
| --- | --- |
| **Status** | Implemented ([action](001-action.md)) |
| **Anchor date** | 2026-12-14 |
| **Related** | [Session control](../003-unified-control/000-plan.md), [OMP control](../004-omp-session-control/000-plan.md) |

## Background

`list` guessed whether a session was running from how recently its transcript changed. A crashed session looked active, and a long-running command looked finished.

## Design / Approach

Ask each harness's own runtime. Keep two questions separate: is the session open, and is it working?

| Harness | Source | Limit |
| --- | --- | --- |
| Claude | Session registry plus a process check | |
| Codex | Shared app-server | Standalone Codex processes are invisible |
| OMP | Roster from the mesh daemon | Instances outside the mesh are invisible; the mesh has no waiting-for-human state |
| Antigravity | `agy conversations list` for presence, its summary database for activity | Activity can lag. Presence is parsed from a text table, so a format change makes discovery fail with an error |

The OMP mesh protocol and Antigravity database are internal interfaces. Versions installed on 2026-12-15: Claude Code 2.1.346, Codex 0.177.4, OMP 19.5.1, Antigravity CLI 1.5.31.

## Alternatives & decisions

| Choice | Reason |
| --- | --- |
| Assume one shared Codex app-server. | That is the normal setup. Finding standalone processes would require inspecting open files. |
| No process scanning, hooks or daemon of our own. | Native sources identify sessions exactly. Processes and sessions don't map one to one. |
| Report an unreachable runtime as an error. Superseded by [002](002-absent-runtimes.md) for absent runtimes during cross-agent discovery. | An empty list would claim that nothing is running. |
| Label transcript estimates `running?` and unknown activity `open`. | Readers must be able to tell a guess from a confirmed state. |
| Never start a runtime to answer `live`. | Looking shouldn't change what is running. |

## Amendments

- 2026-12-16 — [Quiet discovery for absent runtimes](002-absent-runtimes.md)
