# multiagent

Multi-agent harness in Go (inspired by Munder Difflin). An orchestrator ("planner") splits a task
into subtasks and runs them in parallel on terminal coding agents: Claude Code, Codex CLI, Antigravity CLI.
The user talks Turkish; reply in Turkish. Code comments are Turkish; everything the user sees (TUI, web office, logs, errors, `example.yaml`) is English. Prompts sent to agents are English.
No em dashes in prose.

## Commands

- `go test -race ./...` all tests (uses a fake CLI, no real accounts needed)
- `go run ./cmd/multiagent check` verify config and CLIs
- `go run ./cmd/multiagent run [-v] "task"` headless, logs to stderr, report to stdout (`-v`: log tool calls)
- `go run ./cmd/multiagent` TUI
- Config: `multiagent.yaml` (template: `cmd/multiagent/example.yaml`, written by `multiagent init`)

## Architecture

- `internal/cli`: runs each CLI ONCE per task in headless JSON mode and normalizes events.
  Interactive modes need a TTY and cannot be driven over pipes, so never go back to long-lived stdin/stdout processes.
  - claude: `-p <prompt> --output-format stream-json --verbose [--resume id]`. Final `{"type":"result"}` event;
    `rate_limit_event` gives window utilization and `resetsAt`. Verified against real output (`testdata/claude_ok.jsonl`).
  - codex: `exec [extra_args] [resume] --json --skip-git-repo-check [sid] -- <prompt>`. extra_args go BEFORE
    `resume`: the resume subcommand rejects exec flags like `--sandbox`. Events `thread.started`,
    `item.completed` (agent_message), `turn.completed` (usage), `turn.failed`, `error`. Verified on a real run.
    `input_tokens` includes `cached_input_tokens`; the adapter subtracts it to match Claude.
  - antigravity (binary `agy`; replaced the removed Gemini CLI adapter): `-p <prompt> --output-format stream-json [--conversation id]`.
    Events `init`, `step_update` (agent_response text_delta/usage, tool ACTIVE/DONE), `result`.
    `result.usage` is cumulative over the conversation on resume, so usage is summed from step events.
    Verified on real runs (agy 1.3.3, `testdata/antigravity_*.jsonl`) and end to end through the harness.
  - Unix: CLI runs in its own process group; cancel kills the whole group.
- `internal/pool`: Lane = provider + account (rate limits are per account). Worker = slot, not a process.
  Acquire is atomic and spreads load across accounts.
- `internal/limits`: per-lane circuit breaker (rate limit -> cooldown until `resetsAt` or exponential backoff,
  half-open single probe, soft utilization threshold) and global Budget (cost/tokens).
- `internal/orchestrator`: plan (planner returns JSON with `depends_on`, validated: ids, deps, cycles),
  DAG scheduling, dependency outputs injected into prompts, failover to other lanes on rate limit
  (does not consume attempts), retries, timeout, cancel, final synthesis report. TUI reads `Snapshot()` every 300ms.
  - `verify:` (top-level config, optional): shell command the harness runs in workdir after each successful subtask.
    On failure the worker is kept, its session is resumed with the output, and an attempt is consumed.
  - Single-subtask jobs skip synthesis; the subtask prompt asks the agent to summarize in the user's language.
  - `planner.min_words` (default 12, 0 = always plan): shorter single-line tasks without numbered items skip the
    planner. Task prefixes override it: `plan: ...` forces planning, `single: ...` (old alias `tek:`) forces a single subtask.
  - Verify runs are serialized. If verify fails while other subtasks of the job have an agent turn running, it waits
    for them and re-runs once before blaming the subtask.
  - A CLI that cannot start (`cli.ErrNotStarted`) marks that lane broken for the subtask and fails over to another
    lane without consuming an attempt; the subtask fails only when every lane is broken.
  - A turn aborted by a denied command (`Result.Denied`, antigravity only) keeps the worker and resumes the session
    telling the agent which command was denied; it consumes an attempt and does not count against the breaker.
  - `commands.allow` / `commands.deny` (top-level config): single source for shell command prefixes. Becomes
    `--allowedTools`/`--disallowedTools` for claude (appended last), is synced into agy's settings.json at startup
    (rules it added earlier and that left the config are removed; tracked in `multiagent-managed.json` next to it; no `commands` section = file untouched, `allow: []` = rules cleared), and is told to the agent in the prompt (`Lane.AllowedCommands`). Codex is unaffected (sandbox).
  - `-v` (global or `run -v`) logs each tool call with its command line, in the TUI log too.
- `internal/config`: YAML (goccy/go-yaml, strict). Multiple accounts per provider via
  `CLAUDE_CONFIG_DIR` / `CODEX_HOME` (`home:` shortcut; not supported for antigravity).
- `internal/web`: read-only browser view (`-web`, default `127.0.0.1:7777`). `GET /api/state` returns `Snapshot` plus
  log tail; `office.html` (embedded, no external assets) polls it every 500ms and draws a pixel-art office on a canvas:
  one desk per worker, planner at the whiteboard, speech bubbles from `WorkerInfo.Activity`/`ActivityKind`
  (start | text | tool | verify | wait). Open with `?demo` to preview with synthetic state and no agents.
- `internal/testutil/fakecli`: fake CLI that speaks all three formats (claude, codex, antigravity); modes via env
  (FAKE_MODE ok|ratelimit|fail|hang|noresult, FAKE_PLAN, FAKE_DELAY_MS, FAKE_LOG).

## Status (2026-10-12)

Works end to end on the user's Mac with real Claude Code, Codex and Antigravity: planning, parallel subtasks, report.

Known gotchas:
- Claude `--permission-mode acceptEdits` still blocks Bash in headless mode. Allow commands explicitly with
  `--allowedTools "Bash(go *)" ...` in `extra_args` (variadic flag, must stay last; harness appends extra_args last).
- Codex `workspace-write` sandbox blocks tool caches outside the workdir (Go build cache, NuGet, pip). Fix: add them via
  `-c 'sandbox_workspace_write.writable_roots=[...]'` in codex `extra_args` (done in the user's `multiagent.yaml`, verified
  on a real run). Network stays off in the sandbox, so package downloads fail unless
  `-c sandbox_workspace_write.network_access=true` is added.
- Codex runs commands in a login shell. A `GOROOT` exported in the parent environment leaks in and causes
  "compile: version does not match go tool version"; the user's normal terminal does not set it.
- Claude auto-allows built-in read-only commands (`pwd`, `whoami`, ...) even when not in `--allowedTools`;
  other unlisted commands and `--disallowedTools` entries are denied (verified on a real run).
- Antigravity headless cannot prompt for permissions: a shell command that is not allowed is auto-denied
  (`denied_actions`) and the turn ends with an empty response, which the adapter reports as an error.
  Allow rules are prefix matches in `~/.gemini/antigravity-cli/settings.json` under `permissions.allow`,
  e.g. `command(go)`, `command(git status)`. Matching is word-by-word (`go` does not match `gofmt`), every segment
  of a `&&`/`|` chain must match, `$(...)` disables prefix matching, and `deny` beats `allow`. Verified on real runs.
  Interpreters on the list (`python`, `go run`, `dotnet run/test`) can still execute arbitrary code.
- Codex sandbox is enforced on resumed sessions too (verified: write inside workdir ok, outside not created).
- Antigravity always reported `cache_read_tokens: 0` in real runs, so nothing is subtracted from `input_tokens`;
  its token use is high (163k for a small test-writing task).
- Antigravity has no multi-account support: the CLI documents no config-dir override and keeps auth in the keyring.

## TODO (next)

1. Web office is read-only: tasks are still submitted from the TUI or `run`.
