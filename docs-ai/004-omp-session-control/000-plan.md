# 004 — OMP session control: Plan

| | |
| --- | --- |
| **Status** | P0 and P1 implemented ([action](001-action.md)); P2 deferred; P3 unsupported |
| **Anchor date** | 2026-12-15 |
| **Related** | [Unified control](../003-unified-control/000-plan.md), [live discovery](../002-live-discovery/000-plan.md) |

## Background

At first `thread` could control only the OMP sessions it had launched. Codex hosts conversations in a shared server that any client can join. In OMP the CLI process owns the session, so each kind of session needs its own route.

## Goals

| Priority | Capability | Decision |
| --- | --- | --- |
| P0 | Start sessions, and resume and control inactive ones | Build |
| P1 | Control a foreground session while the user keeps using it | Build |
| P2 | Let the user view and control a session managed by `thread` | Deferred until P0 and P1 were built |
| P3 | Control background sessions launched by something else | Explicitly unsupported |

OMP review integration is a separate feature. Mesh messaging as a fallback is out of scope.

## Design / Approach

**P0: managed worker.** A detached copy of `thread` owns an `omp --mode rpc` process and exposes a private socket. `queue` on a saved session starts a worker and switches it to that conversation.

OMP can silently fork a conversation to a new ID when a second process writes to it. Resume therefore checks the mesh and OMP's session lease first, and verifies the session ID and file afterwards. If ownership is unknown, it refuses.

A managed worker can't ask a person anything. `thread` cancels its dialogs so that nothing is approved implicitly, and `status` doesn't report them as blockers.

**P1: foreground extension.** `thread omp install` adds an optional extension that opens a private local socket inside the user's terminal session. The terminal still belongs to the user: `thread` can prompt, steer and interrupt, but can't close it, change its settings or answer its questions.

## Alternatives & decisions

| Choice | Reason |
| --- | --- |
| Keep our RPC supervisor instead of using OMP's daemon. | The daemon supervises processes, not conversations. It merges stdout and stderr into one stream, which is unsafe for framed RPC. RPC also reports when a session has settled, including background wake-ups. |
| Use an extension for P1 instead of `/collab`. | Collab offers similar control, but sharing must be enabled, traffic goes through an external relay by default and we would have to implement its encrypted client. |
| Don't use mesh messages for P1. | They arrive as peer messages, not user prompts, and can't interrupt work or report that it settled. |
| Make the extension opt-in and embed it in the binary. | It lets local processes running as the user drive their terminal. Everything else works without it, and `thread` stays one executable. |
| Refuse to resume sessions launched with `--env`, `--append-system-prompt` or most `-c` settings. | Those values may contain secrets, so they aren't saved. Resuming without them could silently widen a restricted worker's permissions. Profile, approval mode, tools, extra directories, tier, compaction threshold and cache warming are saved and restored. |

These findings come from reading upstream OMP 19.6.1 source and the documentation bundled with 19.5.1 on 2026-12-15, not from running the alternatives. The oldest OMP version that supports resume is unknown.

**If P2 is revisited,** first decide whether the user needs OMP's real terminal interface. If so, host it in a background PTY with the extension, and prove that it reports settlement as reliably as RPC. If a simpler view is enough, a `thread attach` client can keep the RPC worker. `omp join` can't attach to an RPC worker, because only interactive sessions host Collab.

## Amendments

- 2026-12-15 — [Detect installed and running extension versions](002-extension-upgrades.md)
