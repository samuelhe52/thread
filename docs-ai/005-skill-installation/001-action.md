# 005 — Link the agent skill to the checkout

Superseded by [002](002-external-installer.md), which removed everything described here.

## Outcome

`068442d` added local skill management. The installer records the absolute path to the checkout's `skills` directory in `$XDG_CONFIG_HOME/thread/skills-dir` (default `~/.config/thread/skills-dir`). `skillSource` prefers `THREAD_SKILLS_DIR` and falls back to the compiler's source path for development builds without a record. The executable carries no skill content.

Like Prowl, explicit installation replaces symlinks to other sources. Even a link through another agent that resolves to this checkout gets replaced so removing the intermediate link cannot break it. Preflight catches real-file conflicts before any link changes. Each operation checks again because two agent directories can share a single link. Project changes use Go's `os.Root`, which also rejects absolute directory symlinks inside the project.

## Evidence

On 2026-12-16 an isolated install from a checkout with spaces and an apostrophe in its path worked from an unrelated directory. Editing the skill changed what the links exposed immediately. Moving the checkout broke the links as expected. Rerunning the installer updated the source and left a newly detected agent untouched. A targeted install repaired just the requested link.

`SkillTests` covers the original chained OMP link, conflict preflight, shared directories, project containment and removing links after a move.
