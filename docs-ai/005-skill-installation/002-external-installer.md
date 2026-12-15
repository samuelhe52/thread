# 005.002 — Leave skill installation to an external tool

## Context

Linking to the checkout suited the maintainer but made every adopter keep a clone in place. A pull also updated the skill before the binary, so agents could read about commands the installed `thread` didn't have.

## Decision

Remove `thread skills`, `install.sh --skills`, `THREAD_SKILLS_DIR` and the recorded `skills-dir` file. Adopters use `npx skills add samuelhe52/thread -g` or copy `skills/thread` by hand. The maintainer still links agent directories to the checkout, now manually, so edits take effect immediately.

| Alternative | Why not |
| --- | --- |
| Embed the skill and link agents to a copy `thread` extracts. | `thread` would still own installation, refreshes and conflict handling. |
| Install a stub that tells the agent to print the guide from the binary, as Rex does. | It would keep the skill and binary in step, but `thread` would still maintain an installer. |

The maintainer chose an external tool over both. The reasons given here for rejecting them are inferred.

The accepted cost is that the skill and CLI update separately and can drift apart. `npx skills` installs from the default branch, so pushing a skill change publishes it before users rebuild the CLI.

## Evidence

On 2026-12-16, `npx skills add samuelhe52/thread -g` in an isolated home installed the skill to `~/.agents/skills/thread`, with links for Claude Code and Antigravity CLI. The tool has no OMP target, but OMP 19.5.1 listed the skill from the shared directory in `omp render-system`. Whether Antigravity loads it wasn't checked.

## Open issues

- Earlier installs leave `~/.config/thread/skills-dir` behind. Nothing reads it, so it can be deleted.

## Refs

- `068442d` and `cec1081` added the removed code.
