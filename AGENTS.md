# Agent instructions

- Commit directly on `main`. Do not create a branch before committing.
- `thread.py` is one stdlib-only file. Keep it that way: no third-party imports.
- Run `python3 -m unittest discover -s tests` before committing. Tests build synthetic Claude, Codex and OMP stores in a temp dir; never point them at real session stores.
