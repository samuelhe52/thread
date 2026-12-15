# 004.002 — Detect installed and running extension versions

Replacing the binary leaves the optional extension on disk untouched. Reinstalling the file still leaves running terminals on their loaded code. Reporting a single version would make a successful reinstall look like a failed upgrade until the terminal restarted.

`thread omp status` compares the file with the exact copy this binary would install for the selected profile. That catches local edits and a changed socket directory even when the version matches. The version comes from a hash of the embedded JavaScript, so unrelated Go changes don't trigger upgrades.

`thread status ID` compares the terminal's reported version with the embedded version. Older terminals already report the foreground transport, so a missing version there means stale. A mismatch is advisory. Blocking control could prevent a user from interrupting work, and replacing a file automatically could discard edits.

## Evidence

An isolated Bun host loaded the extension from `5c54c0b`. Both checks reported stale. Reinstalling changed only the disk check to current. Restarting the host made both current. `TestExtensionUpgrade` also covers a changed socket directory and an edited file.

The [action log](001-action.md) now records the real-provider handoff test and the corrected review diagnostic. The real-provider run used the earlier extension.
