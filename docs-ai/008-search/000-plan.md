# 008 — Incremental history search

| | |
| --- | --- |
| Status | Implemented ([action](001-action.md)) |
| Anchor date | 2026-12-16 |

A wide search took tens of seconds. Each invocation rereads unchanged files. A common metadata key can force full reconstruction even for a dialogue query. Non-ASCII searches bypass the raw filter.

## Goals

Reuse work across different queries. Keep literal case-insensitive substrings, newest-first limits, field counts, snippets and active branches. Restrict work by session age and agent before refresh. Avoid a daemon and keep cache failures recoverable.

## Decisions to test

Compare scanning extracted dialogue with trigram filtering. Measure cold, warm and updated searches on synthetic stores. Consider storage, disclosure of sensitive content and write costs on active sessions. Exercise multi-file invalidation, scope changes, Unicode, deletion and fallback. Keep the source of truth in the existing parsers.
