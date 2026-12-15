# 003 — One CLI to read and control sessions: Plan

| | |
| --- | --- |
| **Status** | Implemented ([action](001-action.md)) |
| **Anchor date** | 2026-12-15 |
| **Related** | [Live discovery](../002-live-discovery/000-plan.md), [OMP control](../004-omp-session-control/000-plan.md) |

## Background

Codex and Claude each had a separate controller, `codexctl` and `c3tl`, and OMP had none. OMP mattered because it wakes an agent when a background job finishes. Codex doesn't: two overnight Codex workers spent 76–80% of their input tokens checking on jobs.

`thread` already resolved IDs and read every store, so control was added here instead of in a third controller.

## Goals

- One CLI and one skill, with a separate backend per harness.
- Wait on several sessions with one command, define launch presets as roles, and report token use.
- Keep reading usable with no harness running.

Launch and control for Antigravity are deferred. Nobody has investigated whether they're possible.

## Design / Approach

**`thread` manages sessions. Harnesses manage execution.** Background jobs belong to the harness. `thread` has no job watcher, no remote process management and no substitute for Codex's missing wake-ups. `wait` follows each harness's own idea of a settled session. The skill tells orchestrators which harness suits long unattended work.

OMP's wake-ups cover only jobs it runs itself. In a test on 19.5.1, a job launched with a shell `&` never woke the agent.

## Alternatives & decisions

| Choice | Reason |
| --- | --- |
| Give commands the same names, but don't hide different behavior. | `steer` adds input to a running Codex turn but interrupts and resumes Claude. Unsupported operations fail explicitly. |
| Infer the harness from the ID and show it in results. | Callers may pass `--agent`, and a mismatch is an error. They don't have to. |
| Rewrite in Go. | Control needs sockets, subprocess supervision, streaming and cancellation, and one binary can act as its own OMP supervisor. Python was weaker on performance, reliability and packaging; Rust was heavier than needed. This dropped the single-file, standard-library-only rule. |
| Call the context option `--compact-at`. | It sets when the harness compacts. It is not a hard token limit. |
| End a multi-session wait early when a session is blocked, even with `--all`. | Otherwise one permission prompt stays hidden until every other session finishes. |
| Keep Codex settings in `codexctl`'s state file, `$XDG_STATE_HOME/codexctl/threads.json`. | `thread` reads the permissions saved there. Don't delete or rename it as leftover `codexctl` data: sessions without a record can fall back to full access. Compatibility with the old tool is the inferred reason. |
| Keep harness details in separate skill references. | The maintainer asked for the skill to be split up like the code as its scope grew. |
| Control only IDs from known stores or live runtimes. | A transcript path is enough to read a file, but its contents must not choose which session receives a command. |
| Lock each session from the idle check through submission. | Concurrent `queue` calls could otherwise steer a Codex turn or interrupt Claude's handoff. |
