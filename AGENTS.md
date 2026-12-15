# Agent instructions

- Commit directly on `main`. Do not create a branch before committing.
- Keep `thread` a single Go executable. Use the native harness protocols; don't shell out to controller wrappers.
- Run `go test ./...` and `python3 -m unittest discover -s tests` before committing. Tests build synthetic stores in temp directories; never point them at real session stores.
