# OMP

`thread start --agent omp --cwd DIR PROMPT` starts a fresh native RPC session. A private local process keeps it alive across client disconnects. Only workers started this way are controllable. Other OMP sessions can be read; `live` sees managed workers and peers in the OMP mesh, not every standalone TUI.

OMP supports native background-job notifications and can wake on output or completion. It suits long-running work. Let the worker use its native tools to monitor progress and handle failures. `thread wait` waits for native session settlement, not the first assistant reply. Don't have the orchestrator watch a worker's log or take over its jobs.

`thread models --agent omp` lists available models. `--tools none` disables tools. `--approval-mode`, `--profile` and `-c` apply at launch. For usage-sensitive OpenAI workers, a role can set standard tier and `providers.cacheWarming = "off"`. OMP can spend the same provider quota as another harness.

`steer` requires active work. `queue` can change model or effort, not tier or launch configuration. There is no native `thread review` for OMP.

`stop` aborts active work but keeps the worker. `archive` and `stop --kill-processes` shut down the worker; its transcript remains readable. Clean up your own disposable workers when finished. A disconnected worker cannot be steered; inspect saved history before deciding how to recover.
