# 005 — Link the agent skill to the checkout

| | |
| --- | --- |
| **Status** | Superseded by [002](002-external-installer.md) |
| **Anchor date** | 2026-12-16 |
| **Related** | [Unified control](../003-unified-control/000-plan.md) |

## Background

The old instructions required a checkout and three manual links. The OMP link pointed through Claude's directory, so removing Claude's link could break OMP.

## Design

Follow [Prowl's local skill installer](https://github.com/onevcat/Prowl/blob/f4b4bf22bb962b6c19a969ba215f4ebe2e70676d/CLI/Sources/prowl/Skills/SkillsCommandExecutor.swift) and [target selection](https://github.com/onevcat/Prowl/blob/f4b4bf22bb962b6c19a969ba215f4ebe2e70676d/Shared/Sources/ProwlCLIShared/SkillInstallTarget.swift), inspected 2026-12-16. Detect configured agent directories, allow explicit targets, and check for conflicts across the selection before editing any links. Project operations must stay inside the repository. User directories may be shared through symlinks.

Prowl links to an app bundle. Here the maintainer chose direct links to the checkout so skill edits and pulls take effect independently of binary builds. The installer records the checkout's skills directory. It creates agent links only on request. Resolve the source independently of the consuming project's working directory so a repository cannot silently supply a user-wide skill.

A moved checkout leaves dangling links. Reinstall from its new location and repair the selected links. Inspection and removal must still work while the old checkout is missing. Removing a link must leave the checkout, other targets and the OMP extension alone.

## Validation

Use isolated homes and repositories. Exercise a binary outside the checkout, repeat installs, stale and broken links, real files, shared directories, project boundaries, and upgrades without new targets.

## Amendments

- Updated 2026-12-16: Remove skill management from `thread` — see [002-external-installer.md](002-external-installer.md)
