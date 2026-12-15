# `thread read`: size and information retention

**2026-12-15 decision: use 12,000 characters and summarize successful calls by turn.** On 55 sessions this cost 32% fewer tokens than the original 20k default. On the 40 sessions with enough dialogue to evaluate, both answered 91 of 108 handoff questions. They got 89 of the same questions right. The main tradeoff is direct evidence of tool use: a count cannot tell a reader which command ran.

## What changed

The original renderer listed individual calls, showed longer header lists and favored the newest two turns. The revised renderer shortens header lists, groups successful calls, lists failed and pending calls separately and prioritizes the latest prompt and reply. The original 20k view is **not** equivalent to passing `--budget 20000` today.

The `--tools` results below predate the fix for explicit listings collapsing to counts. Current `--tools` and `--outputs` reads omit older calls instead. The default views are unchanged.

We tested five variants of the revised renderer. The target was at least 14 correct answers on 22 earlier-decision questions, without losing latest-outcome accuracy or materially increasing average size.

- **Baseline:** 8k. Shorten older final replies from the end, first to 600 characters and then to 160, before dropping them.
- **A:** 8k. Keep both ends of those replies in a 7:5 ratio (350 and 250 characters at 600). Prefer a paragraph boundary within 10% of the retained length, keeping the total payload fixed.
- **B:** A, but drop progress messages and notes across all turns first, then tool summaries, then failed and pending calls, before shortening older final replies.
- **C:** B, but shorten older prompts to 64 characters and replies to 96 before omitting whole turns rather than dropping the replies alone.
- **D:** Baseline at 12k. No change to clipping priorities.

## Results

### Cost per read

Full CLI output, including the header, footer and final newline. The last column counts reads with a budget-trimming notice, not ordinary tool grouping or header previews.

| View | Mean chars | Mean tokens | Median tokens | P90 tokens | Max tokens | Trimmed /55 |
|---|---:|---:|---:|---:|---:|---:|
| Original 20k | 9,628 | 2,737 | 1,959 | 5,241 | 9,024 | 16 |
| 8k with `--tools` | 5,244 | 1,529 | 1,709 | 2,361 | 4,081 | 26 |
| Baseline | 5,043 | 1,465 | 1,517 | 2,342 | 4,081 | 22 |
| A | 5,044 | 1,463 | 1,517 | 2,304 | 4,198 | 22 |
| B | 5,043 | 1,449 | 1,517 | 2,273 | 4,225 | 22 |
| C | 5,040 | 1,446 | 1,517 | 2,309 | 4,225 | 22 |
| D | 6,524 | 1,857 | 1,517 | 3,364 | 6,369 | 19 |

D cost 392 more tokens per read than the baseline (+27%). The median didn't change. B and C kept just 26 individual failed-call lines across the sample, compared with 72 for the baseline and A, and 95 for D.

| Harness | Sessions | QA sessions | 8k median tokens | 8k mean tokens | D median tokens | D mean tokens | D trimmed |
|---|---:|---:|---:|---:|---:|---:|---:|
| Codex | 19 | 16 | 1,995 | 1,798 | 2,489 | 2,332 | 8 |
| Claude Code | 16 | 12 | 1,546 | 1,509 | 1,546 | 1,912 | 6 |
| OMP | 17 | 9 | 672 | 1,116 | 672 | 1,397 | 5 |
| Antigravity | 3 | 3 | 1,111 | 1,155 | 1,111 | 1,155 | 0 |

The 8k harness breakdown comes from the initial size survey. In that survey 52 of 55 reads were under 2,500 tokens. Grouping successful calls reduced token use by 4.1% versus `--tools` at the same budget and avoided trimming in four sessions.

### Blind question answering

Counts of correct answers supported by a quote. **Dialogue** sums intent, all decisions and outcome. Earlier decisions are a subset of all decisions. Direct tool evidence is scored separately. **Complete** means every accepted dialogue question for that session passed.

| View | Intent /40 | All decisions /32 | Earlier /22 | Outcome /36 | Dialogue /108 | Tool evidence /33 | Complete /40 |
|---|---:|---:|---:|---:|---:|---:|---:|
| Original 20k | 34 | 25 | 16 | 32 | 91 | 22 | 27 |
| 8k with `--tools` | 32 | 18 | 9 | 31 | 81 | 9 | 19 |
| Baseline | 32 | 18 | 9 | 31 | 81 | 0 | 19 |
| A | 33 | 18 | 9 | 32 | 83 | 0 | 19 |
| B | 33 | 18 | 9 | 32 | 83 | 0 | 19 |
| C | 33 | 19 | 10 | 33 | 85 | 0 | 19 |
| D | 35 | 24 | 15 | 32 | 91 | 1 | 27 |

The baseline retained 80 of the 91 dialogue answers the original got right and gained one. Individual tool listings at 8k changed none of the dialogue verdicts. D retained all nine earlier decisions the baseline got right and added six. Only D cleared the decision target; it did so at a higher token cost.

### Did the source passage survive?

This separate check uses all 149 source-backed questions, before grading exclusions. It asks whether the original evidence itself appears, not whether a reader can find an equivalent answer elsewhere. The last row combines the baseline with a second read of the **known** source turn.

| View | Intent /40 | All decisions /34 | Earlier /23 | Outcome /40 | Dialogue /114 | Tool evidence /35 |
|---|---:|---:|---:|---:|---:|---:|
| Original 20k | 37 | 27 | 16 | 40 | 104 | 23 |
| 8k with `--tools` | 36 | 18 | 7 | 40 | 94 | 9 |
| Baseline, A or B | 36 | 18 | 7 | 40 | 94 | 0 |
| C | 36 | 19 | 8 | 40 | 95 | 0 |
| D | 37 | 24 | 13 | 40 | 101 | 1 |
| Revised renderer at 20k | 38 | 28 | 17 | 40 | 106 | 1 |
| Baseline + known-turn reread | 39 | 34 | 23 | 40 | 113 | 19 |

Why didn't keeping both ends help? Among the 22 graded earlier decisions, 15 original passages were absent from the baseline. Seven lay outside both the first 350 and last 250 characters, five were near an end but still lost to trimming, and three came from intermediate messages. Pairing changed only five QA sessions relative to B.

### Recovery after an 8k read

- For missing passages, run `thread read ID --turns N` using the first source turn containing the quote. This recovered all 16 missing earlier-decision passages. When a blind reader had to choose one turn from the question and baseline view alone, it recovered 9 of 16. The median second read was 4,544 characters. This measures passage recovery, not a second QA score.
- For tool questions, add `--tools`. Even with the correct turn, only 19 of 35 passages appeared. Of the 16 misses, 15 rereads still showed a summary. Adding `--budget 0` recovered all 16, at a median 15,398 characters and a maximum 83,263.

## Method

1. **Select sessions.** Take `thread list -n 100 --json` without subagents. Keep idle or closed entries in the 24 hours ending at the newest entry (2026-12-15 12:24 UTC). The list extended past the cutoff. Exclude one empty session: 55 remain across 13 working directories. For QA require at least 1,000 characters of user and assistant text: 40 remain across 11 directories, including 29 multi-turn sessions.
2. **Freeze and replay.** Capture `thread read ID --agent AGENT --json` and the text views for each ID. Replay the same turns and fixed header and footer through isolated Go renderer variants. All 55 baseline outputs matched the captured text byte for byte. Count Unicode characters and local `tiktoken` 0.14.0 `o200k_base` tokens with `encode_ordinary`. Use linearly interpolated inclusive percentiles. One session grew from two to three turns between the initial size survey and the QA snapshot. The tables use the latter throughout; initial means were 2,735 tokens for the original, 1,468 for the baseline and 1,531 with `--tools`.
3. **Build the answer key without seeing any candidate view.** Use the source dialogue and up to 32 evenly spaced nonfailed tool lines, each limited to 155 characters. Exclude tool outputs and diffs. For the eight dialogues over 24k characters, sample up to 12 evenly spaced turns, keeping the first two prompts and last reply per turn where available. Give each selected message `max(700, floor(23500 / message count))` characters, split between its ends. Mask likely credentials and long opaque strings before model calls.
4. **Generate probes.** Ask a stateless model for one useful, specific, non-leading question per category: initial goal or constraint, consequential decision or rationale, last substantive outcome or blocker, and a command or target requiring direct tool evidence. Request a short answer key and one contiguous source quote, or leave the category empty. Check the quote against the appropriate source. Of 160 possible questions, 11 were empty. A decision counts as earlier when its last matching source turn precedes the final turn.
5. **Read blind.** Shuffle the questions per session, then give an independent, tool-free reader the questions and a single rendering without the footer, not the key or other views. Require a short answer and one supporting verbatim excerpt, or abstention. Reuse answers for identical views. The five-variant replay had 97 distinct reader inputs: 40 cached baselines and 57 new reads.
6. **Grade.** Reject abstentions and quotes absent from the view. Normalize Unicode with NFKC, case-fold and collapse whitespace for matching. For tools, require an individual call line, not a header, count or assistant claim. Randomize distinct candidates and have a separate grader check the essential fact and its cited support, allowing equivalent wording. The original grader rejected eight reference questions, leaving 141: 108 dialogue and 33 tool questions. Freeze that set and reuse identical answer/quote verdicts across variants. Generation, reading and grading used separate stateless calls to the configured `smol` model tier. The passage-survival check instead matches the reference quote directly, stripping synthetic turn labels.

## Scope and earlier evidence

These are paired measurements on one user's recent sessions, not a representative workload. The questions are model-generated, not actual follow-up requests. A reader can miss visible evidence, or answer correctly using another passage. Small score differences can reflect model variation. The model tier was not pinned to a revision. Raw transcripts, IDs and private questions are not published, so a fresh run can reproduce the method, not the exact sample.

Before always grouping successful calls, a synthetic size check used `BudgetTests.long_thread` in `tests/test_thread.py`. Each turn has a repeated prompt, one shell call and a repeated reply. At 1, 5 and 40 turns, the 8k view returned 3,379, 7,913 and 7,914 characters versus 3,379, 14,426 and 19,903 at 20k. The 40-turn 8k view retained all prompt prefixes but just one reply. This fixture tests the cap, not whether an agent can continue the work.

An earlier, separate analysis of 172 pre-CLI reads found a median of three tool calls and 16.8k characters in total, with 8.1k characters on the first look. Of 62 first-pass parsers, 51 clipped items. In a later sample of 87 default CLI reads, 28 were trimmed, 17 were piped through another command and 51 had no follow-up read. These observations motivated the smaller budgets; they did not compare the renderer variants above.

| Earlier simulation | Mean characters | Facts retained relative to 20k |
|---|---:|---:|
| 20k | 13,300 | 100% |
| 12k | 9,300 | 94% |
| 8k | 6,800 | 87% |
| 6k | 5,300 | 79% |
| Last reply only | 1,200 | 30% |

That simulation counted facts cited in historical agents' replies. Dropping tool calls cost about one percentage point at 8k. An outline of short prompt–reply pairs with extra detail for recent turns did worse than shortening older messages. Neither result is a blind QA score.

## Incremental history search

2026-12-16, macOS arm64. CLI wall time in milliseconds, median of five runs on a temporary Claude store. Both binaries were started once before timing. Cold means a fresh SQLite index with the OS file cache left intact. Warm means an index already built by a search for `usage`. Each command used `find TEXT --in user -n 150 --json`. Warm JSON matched the baseline for each row.

| Prompt search | Matching sessions | Before (`45777f2`) | Cold | Warm |
| --- | ---: | ---: | ---: | ---: |
| Word repeated in assistant metadata | 4 | 437.4 | 190.7 | 26.2 |
| Sparse word unique to prompts | 4 | 51.6 | 191.0 | 27.2 |
| Missing word | 0 | 29.7 | 190.6 | 13.4 |
| Common prompt word | 124 | 434.9 | unmeasured | 176.0 |

The fixture contained 128 files totaling 132.6 MB. Each had one prompt and 256 pairs of short assistant replies with usage metadata and repetitive 3.6 KB tool results. The dialogue index occupied 72 KiB. Appending one matching prompt to one file before each query took 17.8 ms per search including refresh. This tool-heavy fixture favors small dialogue indexes. It does not measure indexing tool output or long, varied conversations.

A separate SQLite comparison used 1,000 synthetic dialogue strings of 2,000 words each, drawn from a small vocabulary. For a term in ten sessions, scanning normalized text with `instr` took 26.8 ms per query versus 0.06 ms to intersect two trigrams with FTS5 (`detail=column`, contentless). These means over ten queries exclude verification. Building the tables took 40 ms and 339 ms respectively. The index trades slower initial ingestion for faster repeated candidate selection.
