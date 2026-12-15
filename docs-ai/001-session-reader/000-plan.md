# 001 — Read a session in one call: Plan

| | |
| --- | --- |
| **Status** | Implemented ([action](001-action.md)) |
| **Anchor date** | 2026-12-06 |
| **Related** | [Benchmarks](../../BENCHMARKS.md) |

## Background

Agents are often handed a session ID and expected to pick up the work. Across 172 such reads, the median agent made three tool calls and pulled 16.8k characters into context, usually after searching for the file and writing a throwaway parser.

The maintainer also didn't want their workflow to depend on Claude Code, in case they stopped using it. The reader therefore had to be callable by any agent.

## Goals

One command resolves an ID in any harness's store and returns enough to continue, within a fixed size. Reading must work offline, without the harness running.

## Alternatives & decisions

| Choice | Reason |
| --- | --- |
| Show messages first and leave tool output out. | Most hand-written parsers extracted only messages. A third included tool calls and a fifth included output. |
| Cap the output and name what was trimmed, with the command that recovers it. | A silent cut looks like a complete transcript. |
| Follow the live branch in Claude and OMP transcripts. | Rewinds leave abandoned messages in the file. Parallel tool calls also sit off the main chain, so dropping everything off-branch would lose real work. |
| Build a standalone CLI, not a feature of one harness. | Every agent can call it, and it outlives any one subscription. |
| Ship a skill with the CLI. | Agents otherwise keep searching the stores by hand. |

## Amendments

- Updated 2026-12-15: 12k default, successful calls summarized — see [002-read-budget.md](002-read-budget.md)
