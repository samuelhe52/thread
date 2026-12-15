# Agent instructions

- Commit directly on `main`. Do not create a branch before committing.
- Keep `thread` a single Go executable. Use the native harness protocols; don't shell out to controller wrappers.
- Run `go test ./...` and `python3 -m unittest discover -s tests` before committing. Tests build synthetic stores in temp directories; never point them at real session stores.
- [`docs-ai/README.md`](docs-ai/README.md) indexes the design decisions, including limits that are deliberate. Check it before reporting a missing capability as a gap or proposing to fill it.
- Use the `write-ai-doc` skill for substantial features and decision-shaping fixes. If the skill isn't installed, ask before writing a docs-ai record.
