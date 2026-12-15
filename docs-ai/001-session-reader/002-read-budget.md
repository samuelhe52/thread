# 001.002 — 12k default and tool summaries

## Context

The 20k default was larger than most reads needed. An 8k default halved the cost, but readers could then answer only 9 of 22 questions about earlier decisions, against 16 at 20k.

## Decision

| Choice | Reason |
| --- | --- |
| Default to 12k characters. | It matched the original 20k view on handoff questions (91 of 108) with 32% fewer tokens. |
| Summarize successful calls by turn; list failed and pending calls. | At 8k, listing every call changed no dialogue answer. The cost is direct evidence: a count can't show which command ran. |
| Keep clipping older replies from the end. | Keeping both ends, dropping progress messages first and preserving prompt–reply pairs recovered at most one more earlier decision at 8k. Many lost passages were in the middle of a reply. |
| With `--tools` or `--outputs`, never collapse calls to counts. Trim dialogue, then omit the oldest calls and report how many. | The first version silently returned counts to a caller who had asked for the calls. |

Rerun the method in [BENCHMARKS.md](../../BENCHMARKS.md) before changing the budget or clipping order.

## Evidence

The benchmark covers 55 of one user's sessions with model-generated questions. `TestReadTrimsOlderDialogueBeforeExplicitCalls` and `test_explicit_tools_keep_newest_calls_and_their_results` cover explicit calls.

## Refs

`15cc4ab`, `72c7104`
