# Codex

`thread start --agent codex --cwd DIR PROMPT` uses the shared app-server daemon. Standalone sessions aren't visible to `live`. For a requested launch with no daemon, use `codex app-server daemon start`. `thread models --agent codex` lists supported efforts and tiers.

Don't choose Codex for long unattended monitoring that needs automatic wake-up on background command completion. Flag this limitation if the user proposes it. Repeated model calls to poll progress can be expensive even with cached input.

Launch defaults: `--sandbox danger-full-access --ask-for-approval never --approvals-reviewer auto_review`. `thread` reapplies saved permissions on queued turns and configuration on reload. Other clients may not. Inspect `status` for pinned settings and `lastTurnPermissions`. Untracked sessions can receive the full-access defaults; preserve the user's requested restrictions.

`steer` guides an active turn without interrupting it. `queue` keeps current inference settings unless given overrides or a role. Stored items may lag an active turn. A `serverRequest` needs a client response that `thread` cannot provide; report the blocker.

## Review

`thread review --agent codex --cwd DIR --base main` runs the native review. Omit the target for uncommitted changes. Choose one of `--base`, `--commit` or minimal `--instructions` only when no built-in target fits. Don't restate the reviewer's instructions. Read `review` in the response.

Background the entire command for long reviews. A review may keep running after a disconnect or `--wait` timeout. Check `thread status ID` before starting another review. If still active, run `thread wait ID`, then `thread result ID` when it finishes.

## Stop and archive

`stop` interrupts the turn, not necessarily its commands. `stop --kill-processes` archives and unarchives to end daemon-managed processes while keeping the thread usable. `archive` ends those processes and leaves the thread archived.
