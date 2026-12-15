# 003 — One CLI to read and control sessions: Action Log

## Timeline

| Date | Change | Ref |
| --- | --- | --- |
| 2026-12-15 | Go port, three controllers, roles, multi-session waits and usage | `a55b983`–`9833f33` |
| 2026-12-15 | Fixes from four review rounds | `2b78edd`–`74b0a81` |

## Outcome & current state (as of 2026-12-15)

The Python implementation is gone. Each controller is a package under `internal/`; `sessions.go` routes commands and `roles.go` resolves presets.

Unlike the old symlinked script, the installed binary doesn't follow the checkout. Run `./install.sh` after changing the source.

## Evidence

The reviews found failures that should guide later control changes:

| Failure | Rule |
| --- | --- |
| Codex history can be missing a live turn or call it interrupted, so `wait` reported active work as finished. | Check the daemon's live state before trusting stored history (`TestWaitProvisionalHistory`). |
| A Codex review keeps running after its client disconnects (checked against Codex 0.177.4). | On timeout, say it may still be running. Don't claim it was interrupted. |
| A rejected Codex submission still changed the session's permissions. | Save settings only after the harness accepts them. |
| A lost connection made an accepted OMP prompt look unsent. | Keep it pending until the outcome is known, to avoid duplicate work. |

Before the review fixes, short live launches passed on all three harnesses, as did a multi-session wait and an OMP follow-up. The fixes were checked with regression tests, not by repeating those runs.

## Open issues

The maintainer declined the first two on 2026-12-15 and left the third out of the fixes they selected, without giving a reason.

- **Outside Codex clients can race `queue`.** Another client can start work between our idle check and submission, turning the message into a steer. Codex's native queue API avoids this but doesn't accept our permission and inference overrides.
- **Names that look like ID prefixes can't be used as names.** A worker called `deadbeef` is reachable only by ID.
- **OMP `result` can pair an old reply with a new error.** If a follow-up fails without a reply, the previous reply is returned with the follow-up's error.
- Compaction at the configured threshold, hours-long unattended runs and native reviews through `thread review` had not been tested live when the port landed. No later live test is recorded.
