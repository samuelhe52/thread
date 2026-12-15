# 008 — Incremental history search

## Decision

A common JSON key used to trigger full parses even when absent from dialogue. A raw byte filter could also miss escaped or reconstructed text. The index now consumes the same active `searchFields` as the verifier. An unchanged session can be skipped only when the index rules it out. Every candidate still goes through the parser, preserving counts, ordering, labels and current metadata.

[Measurements](../../BENCHMARKS.md#incremental-history-search) favored a contentless SQLite FTS5 trigram index over scanning extracted text for each query. Keeping only the session and column for each trigram saves space. It loses adjacency, so `searchQuery` intersects a bounded set of quoted trigrams and `findMatches` checks the full literal. `searchFold` follows Go's Unicode simple folding. One- and two-character queries bypass the index. Tool fields join the index on demand because their volume can dominate dialogue.

## Freshness

`searchStamp` includes all segment paths, sizes, nanosecond modification times and the active Codex rollout for multi-segment sessions. An edit can change the active branch without touching either file. See `test_find_index_codex_branch_and_ancestor`. A stamp change during parsing prevents publication. A transaction replaces postings and their stamp together. An unavailable cache falls back to direct parsing. Bump the database filename version when parser or folding changes could invalidate a negative.

## Limits

A cold miss must parse the eligible history. Broad hits still require source reads. A same-size rewrite that preserves the modification timestamp and path can evade invalidation. The index contains sensitive fragments even without stored message bodies. Performance on personal stores remains unmeasured.
