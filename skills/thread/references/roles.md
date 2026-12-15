# Roles and context

`thread roles` reads `$XDG_CONFIG_HOME/thread/roles.toml` (default `~/.config/thread/roles.toml`). A role names a harness and launch options. Use underscores in TOML instead of flag hyphens. Keep model choices here, not in worker prompts.

```toml
default_role = "worker"

[roles.worker]
agent = "omp"
effort = "high"
tier = "default"
compact_at = 150000

[roles.worker.config]
"providers.cacheWarming" = "off"
```

`start` uses `default_role` and `review` uses `review` if configured for the chosen harness. `queue` never applies a role implicitly. Explicit flags override presets. Inspect resolved options with `thread start --role worker --dry-run` before launching. Use `thread COMMAND --help` for the available flags.

`--compact-at 150k` requests automatic compaction around 150,000 tokens. It isn't a hard context or spending limit. The harness decides when to compact. Keep the requested value distinct from measured context size in `thread usage ID`.
