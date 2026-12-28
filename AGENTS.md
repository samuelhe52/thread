# Agent instructions

- Do not commit unless asked.
- When you're instructed to commit, commit directly on `main`, unless the instructions explicitly says otherwise.
- Keep `thread` a single Go executable. Use the native harness protocols; don't shell out to controller wrappers.
- Run `go test ./...` and `python3 -m unittest discover -s tests` before committing. Tests build synthetic stores in temp directories; never point them at real session stores.
- [`docs-ai/README.md`](docs-ai/README.md) indexes the design decisions, including limits that are deliberate. Check it before reporting a missing capability as a gap or proposing to fill it.
- Use the `docs-ai` skill before changing non-trivial behavior, and for substantial features and decision-shaping fixes. If the skill isn't installed, ask before writing a docs-ai record.
