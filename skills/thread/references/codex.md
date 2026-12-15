# Codex

Don't choose Codex for long unattended monitoring: it doesn't wake when background commands complete, and polling is expensive. Flag this if the user proposes it.

Codex launches with full access and no approvals by default. `thread` preserves a session's saved permissions on follow-ups, but untracked sessions can receive the full-access defaults. Check `status` and pass the user's requested restrictions explicitly.

`steer` guides an active turn without interrupting it. Items in `status` may lag an active turn. `thread` can't answer a `serverRequest`; report the blocker.

## Review

Run long reviews in the background. A review may keep running after a disconnect or timeout, so check `status` before starting another.

## Stop

`stop` interrupts the turn, but its commands may survive. `stop --kill-processes` also asks Codex to end the commands it tracks for that thread, which stays usable. `trackedTerminalsEmpty: true` means Codex tracks none any more. Without it, check before assuming they ended. Subagents' commands and detached commands may survive. There is nothing to `release`. Don't run `codex archive` unless the user asks: it files away the thread and its subagents.
