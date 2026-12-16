# 002.002 — Quiet discovery for absent runtimes

On 2026-12-16 an OMP token left behind after shutdown caused a warning on every `thread live`. A missing Codex socket or an uninstalled `agy` had the same effect. The original rule warned on every unreachable runtime so users could tell an incomplete roster from an empty one. That made a normal installation with just one agent look broken.

Across agents, skip missing CLIs and missing or refused daemon sockets. Keep the diagnostic when the caller selects the agent. An aggregate result describes the sessions that reachable sources can see. A stale socket and a temporarily stopped listener look alike, so use `--agent` to diagnose either.

Keep this distinction at the reporting boundary. Missing Antigravity discovery leaves saved activity unknown. OMP workers can still respond independently of the mesh. A missing token beside an existing mesh socket, a failed handshake or a broken worker still warrants a warning. A failed cross-agent name lookup should omit absent backends while retaining the lookup failure. Control and OMP ownership checks retain their existing requirements.

## Evidence

`test_absent_runtimes_only_warn_when_selected` compares both listing commands against missing and stale sockets and a missing CLI. `test_aggregate_discovery_reports_broken_sources` covers a missing token beside a socket and malformed CLI output. `TestAbsentMeshKeepsWorkerResultsAndOwnershipChecks` shows why `CheckOMPPeers` must stay stricter than discovery. A refused connection leaves ownership unverified even when the listing suppresses that warning.
